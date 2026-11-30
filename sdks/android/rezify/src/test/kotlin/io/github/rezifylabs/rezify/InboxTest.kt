package io.github.rezifylabs.rezify

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class InboxTest {
    private val alice = Identity("alice", "h1")
    private val bob = Identity("bob", "h2")

    private class Stream(val who: String, val onEvent: (String, String) -> Unit) {
        val end = CompletableDeferred<Unit>()
        var cancelled = false
        fun changed(n: Int) = onEvent("changed", "{\"unread\":$n}")
    }

    private class FakeApi : InboxApi {
        val streams = mutableListOf<Stream>()
        val refuse = ArrayDeque<RezifyException>()
        val lists = mutableListOf<String>()
        val updates = mutableListOf<Pair<Int, InboxAction>>()
        var unread = 0
        var during: () -> Unit = {}
        var tries = 0

        override fun listInbox(who: Identity, view: InboxView, pageSize: Int, pageToken: String): InboxPage {
            lists += who.externalId
            during()
            return InboxPage(emptyList(), "", unread)
        }
        override fun updateInbox(who: Identity, notificationIds: List<String>, action: InboxAction): Int {
            updates += notificationIds.size to action
            during()
            return unread
        }
        override fun markAllInboxRead(who: Identity, before: String): Int = 0

        override suspend fun inboxStream(who: Identity, onEvent: (String, String) -> Unit) {
            tries++
            refuse.removeFirstOrNull()?.let { throw it }
            val s = Stream(who.externalId, onEvent).also { streams += it }
            try {
                s.end.await()
            } finally {
                if (!s.end.isCompleted) s.cancelled = true
            }
        }
    }

    private inner class T(val test: TestScope, who: Identity? = alice) {
        val api = FakeApi()
        var who = who
        var key = "pk_test_a"
        val visible = MutableStateFlow(true)
        val got = mutableListOf<Pair<String?, Int>>()
        val posted = mutableListOf<() -> Unit>()
        var hold = false
        val inbox = Inbox(
            session = { this.who?.let { Inbox.Session(api, key, it) } },
            visible = visible,
            scope = test.backgroundScope,
            deliver = { if (hold) posted += it else it() },
            now = { test.currentTime },
            random = { 0.5 },
            io = StandardTestDispatcher(test.testScheduler),
        )
        fun listen() = inbox.onChange { got += it.externalId to it.unread }
        fun go(ms: Long) { test.advanceTimeBy(ms); test.runCurrent() }
        fun become(id: Identity?) { who = id; inbox.userChanged(login = id != null); test.runCurrent() }
    }

    private fun run(who: Identity? = alice, body: suspend T.() -> Unit) = runTest { T(this, who).body() }
    private fun server(status: Int, after: Long? = null) = RezifyException(status, "x", after)

    @Test fun tellsEachCountAndStopsWithTheListener() = run {
        val sub = listen()
        go(0)
        api.streams[0].changed(3)
        api.streams[0].onEvent("other", "{\"unread\":9}")
        api.streams[0].onEvent("changed", "junk")
        api.streams[0].changed(100)
        assertEquals(listOf("alice" to 0, "alice" to 3, "alice" to 100), got)
        sub.close()
        go(0)
        assertTrue(api.streams[0].cancelled)
        go(600_000)
        assertEquals(1 to 0, api.streams.size to api.lists.size)
    }

    @Test fun oneConnectionForManyListeners() = run {
        val a = listen()
        val b = listen()
        go(0)
        api.streams[0].changed(2)
        assertEquals(1 to 4, api.streams.size to got.size)
        a.close()
        a.close()
        go(0)
        assertFalse(api.streams[0].cancelled)
        listen() // a later listener starts with what is known
        assertEquals("alice" to 2, got.last())
        b.close()
    }

    @Test fun connectsAgainAfterANormalEndAndBacksOffAfterShortOnes() = run {
        listen()
        go(30_000)
        api.streams[0].end.complete(Unit)
        go(2_499)
        assertEquals(1, api.streams.size)
        go(1)
        assertEquals(2, api.streams.size)
        // Ends at once, again and again: 0.75, 1.5, 3, 6, 12, 24, then 45 s.
        repeat(120) {
            api.streams.forEach { s -> s.end.complete(Unit) }
            go(1_000)
        }
        assertTrue("${api.tries}", api.tries in 7..10)
    }

    @Test fun waitsForRetryAfterAlsoWhenTheAppComesBack() = run {
        api.refuse += server(429, 60)
        listen()
        go(0)
        repeat(5) {
            visible.value = false
            go(1_000)
            visible.value = true
            go(9_000)
        }
        assertEquals(1, api.tries)
        go(11_500) // 60 s and no spread yet
        assertEquals(1, api.tries)
        go(1_500)
        assertEquals(2, api.tries)
    }

    @Test fun aRefusalIsTriedAgainAtALoginOrEveryFiveMinutes() = run {
        repeat(3) { api.refuse += server(401) }
        listen()
        go(100_000)
        visible.value = false
        go(100)
        visible.value = true
        go(100)
        assertEquals(1, api.tries)
        become(alice)
        assertEquals(2, api.tries)
        go(200_000)
        assertEquals(3, api.tries)
        assertEquals(0, api.lists.size)
        go(300_000)
        assertEquals(1, api.streams.size)
    }

    @Test fun aReplacedStreamRestsUntilTheUserComesBack() = run {
        listen()
        go(0)
        api.streams[0].onEvent("replaced", "{}")
        api.streams[0].end.complete(Unit)
        go(200_000)
        assertEquals(1, api.tries)
        visible.value = false
        go(1)
        visible.value = true
        go(10_000)
        assertEquals(2, api.tries)
    }

    @Test fun withoutARealtimeRoleTheCountIsReadNowAndThen() = run {
        api.unread = 4
        api.refuse += server(404)
        listen()
        go(0)
        assertEquals(listOf("alice" to 0, "alice" to 4), got)
        go(300_000)
        assertEquals(3 to 1, got.size to api.tries)
    }

    @Test fun anAppInTheBackgroundLetsGoAfterAWhile() = run {
        listen()
        go(0)
        visible.value = false
        go(20_000)
        visible.value = true
        go(20_000)
        assertFalse(api.streams[0].cancelled)
        visible.value = false
        go(400_000)
        assertTrue(api.streams[0].cancelled)
        assertEquals(1 to 0, api.tries to api.lists.size)
        visible.value = true
        go(0)
        assertEquals(2, api.tries)
    }

    @Test fun neverConnectsWhileInTheBackground() = run {
        visible.value = false
        listen()
        go(900_000)
        assertEquals(0 to 0, api.tries to api.lists.size)
    }

    @Test fun followsTheUserAndTellsNobodysCountToTheNext() = run(null) {
        listen()
        go(0)
        assertEquals(0, api.tries)
        become(alice)
        api.streams[0].changed(7)
        become(bob)
        assertTrue(api.streams[0].cancelled)
        assertEquals("bob", api.streams[1].who)
        api.streams[0].changed(9) // late
        become(null)
        assertTrue(api.streams[1].cancelled)
        assertEquals(listOf(null to 0, "alice" to 0, "alice" to 7, "bob" to 0, null to 0), got)
    }

    @Test fun aUserWhoLeftWithNobodyListeningLeavesNoCount() = run {
        val sub = listen()
        go(0)
        api.streams[0].changed(7)
        sub.close()
        got.clear()
        who = bob // not told
        listen()
        assertEquals(listOf<Pair<String?, Int>>("bob" to 0), got)
    }

    @Test fun aLateEventLeavesNoCountForTheNextUser() = run {
        listen()
        go(0)
        become(bob)
        api.streams[0].changed(9)
        listen()
        assertEquals(listOf("alice" to 0, "bob" to 0, "bob" to 0), got)
    }

    @Test fun anotherEnvironmentsUserWithTheSameIdIsAnotherUser() = run {
        listen()
        go(0)
        api.streams[0].changed(7)
        key = "pk_test_b"
        become(alice)
        assertEquals(listOf("alice" to 0, "alice" to 7, "alice" to 0), got)
        assertEquals(2, api.streams.size)
    }

    @Test fun aFreshHashConnectsAgainAndTellsNobody() = run {
        listen()
        go(0)
        become(Identity("alice", "h9"))
        assertEquals(2 to 1, api.streams.size to got.size)
        assertTrue(api.streams[0].cancelled)
    }

    @Test fun aChangeThatWaitedForTheMainThreadIsDroppedWhenTheUserLeft() = run {
        listen()
        go(0)
        hold = true
        api.streams[0].changed(5)
        become(null)
        posted.forEach { it() }
        assertEquals(listOf("alice" to 0, null to 0), got)
    }

    @Test fun anEarlierListenerThatSignsOutOrClosesKeepsTheOldUsersChangeFromLaterOnes() = run {
        val later = mutableListOf<InboxChange>()
        var second: AutoCloseable? = null
        inbox.onChange { if (it.unread == 7) become(null) else if (it.unread == 8) second?.close() }
        second = inbox.onChange { later += it }
        go(0)
        api.streams[0].changed(8)
        assertEquals(listOf(InboxChange(0, "alice")), later)
        second = inbox.onChange { later += it }
        api.streams[0].changed(7)
        assertEquals(listOf(InboxChange(0, "alice"), InboxChange(8, "alice"), InboxChange(0, null)), later)
    }

    @Test fun aClosedListenerGetsNothingMore() = run {
        val sub = listen()
        go(0)
        hold = true
        api.streams[0].changed(5)
        sub.close()
        posted.forEach { it() }
        assertEquals(listOf<Pair<String?, Int>>("alice" to 0), got)
    }

    @Test fun callsNeedAUserAndDropAnAnswerThatComesAfterTheyChanged() = run {
        listen()
        api.during = { who = bob }
        assertTrue(runCatching { inbox.list() }.exceptionOrNull() is UserChangedException)
        who = alice
        api.unread = 5
        assertEquals("the user changed", runCatching { inbox.archive("a") }.exceptionOrNull()?.message)
        assertEquals(listOf<Pair<String?, Int>>("alice" to 0), got)
        who = null
        assertTrue(runCatching { inbox.unread() }.exceptionOrNull() is IllegalStateException)
        assertThrows(IllegalArgumentException::class.java) { kotlinx.coroutines.runBlocking { inbox.list(pageSize = 51) } }
    }

    @Test fun changesGoInGroupsOf50AndAreTold() = run {
        listen()
        api.unread = 6
        assertEquals(6, inbox.markRead(*Array(120) { "id$it" }, "id0"))
        assertEquals(listOf(50 to InboxAction.READ, 50 to InboxAction.READ, 20 to InboxAction.READ), api.updates)
        assertEquals(listOf("alice" to 0, "alice" to 6), got)
        assertTrue(runCatching { inbox.archive() }.exceptionOrNull() is IllegalArgumentException)
        api.updates.clear()
        api.during = { who = bob } // the rest is not sent as the next user
        assertTrue(runCatching { inbox.markRead(*Array(60) { "id$it" }) }.isFailure)
        assertEquals(1, api.updates.size)
    }

    @Test fun readsTimes() {
        assertEquals(1764496800123L, parseTime("2025-11-30T10:00:00.123456Z").time)
        assertEquals(1764496800500L, parseTime("2025-11-30T10:00:00.5Z").time)
        assertEquals(1764496800000L, parseTime("2025-11-30T10:00:00Z").time)
        assertEquals(0L, parseTime("soon").time)
    }
}
