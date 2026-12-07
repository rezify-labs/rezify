package io.github.rezifylabs.rezify

/** Small persistent key-value storage; SharedPreferences in the app, a map in tests. */
internal interface KeyValue {
    fun get(key: String): String?
    fun put(values: Map<String, String?>)

    /** The value at [key], creating it with [make] atomically when absent. */
    fun getOrPut(key: String, make: () -> String): String
}

/**
 * What the app wants the server to know (token, user, app version) and what the server
 * was last told. [Registration.sync] closes the gap; it runs in a WorkManager job, so a
 * change made offline or before a process death is still delivered.
 */
internal class Registration(private val kv: KeyValue, private val now: () -> Long = System::currentTimeMillis) {
    private data class Known(val token: String, val externalId: String?, val appVersion: String)

    private class Desired(val token: String, val identity: Identity?, val appVersion: String) {
        val known get() = Known(token, identity?.externalId, appVersion)
    }

    val token: String? get() = kv.get(K_TOKEN)

    internal fun get(key: String): String? = kv.get(key)
    val identity: Identity? get() = identityAt(K_ID, K_HASH)

    val installationId: String
        get() = kv.getOrPut(K_INSTALLATION) { java.util.UUID.randomUUID().toString() }

    fun setToken(token: String) {
        require(token.isNotEmpty())
        if (rotateToken && token == kv.get(K_RETIRED)) return // the old token, delivered late
        kv.put(mapOf(K_TOKEN to token, K_ROTATE to null))
    }

    /**
     * Where the state belongs, kept so a worker or a token that starts the process can work
     * before the app calls init (Flutter and React Native call it late). An app key names one
     * environment: another one knows neither the user's hash nor what the old one was told. A
     * new base URL alone is the same environment, and keeps a logout still waiting to be sent.
     */
    fun setServer(appKey: String, baseUrl: String) {
        val known = kv.get(K_APP_KEY)
        if (known == appKey && kv.get(K_BASE_URL) == baseUrl) return
        val values = mutableMapOf<String, String?>(K_APP_KEY to appKey, K_BASE_URL to baseUrl)
        if (known != null && known != appKey) {
            (SENT + OWNER + listOf(K_ID, K_HASH)).forEach { values[it] = null }
        }
        kv.put(values)
    }

    /** The app key and base URL of the last init, or null before the first. */
    val server: Pair<String, String>?
        get() = kv.get(K_APP_KEY)?.let { key -> kv.get(K_BASE_URL)?.let { key to it } }

    fun setAppVersion(version: String) = kv.put(mapOf(K_APP_VERSION to version))

    /** Log in as [identity]: a verified registration moves the token to this user. */
    fun login(identity: Identity) {
        val values = mutableMapOf<String, String?>(K_ID to identity.externalId, K_HASH to identity.hash)
        // Same user, fresh hash (the secret was rotated): logout must use the new one.
        if (kv.get(K_OWNER_ID) == identity.externalId) values[K_OWNER_HASH] = identity.hash
        if (kv.get(K_SENT_ID) == identity.externalId) values[K_SENT_HASH] = identity.hash
        kv.put(values)
    }

    /**
     * Log out. The server leaves a user's active device alone on an anonymous registration,
     * so [sync] first deactivates the device as the user the server last saw, then registers
     * it anonymously: the next user of the phone does not get the previous user's pushes.
     * Deciding that in [sync], which runs one at a time, avoids racing a sync in flight.
     */
    fun logout() = kv.put(mapOf(K_ID to null, K_HASH to null))

    /** Set when the token must be replaced; cleared by [setToken] with the new one. */
    val rotateToken: Boolean get() = kv.get(K_ROTATE) != null

    /** Whether [sync] has anything to send. */
    fun pending(): Boolean = desired()?.let { it.known != known() || stale() } ?: false

    /**
     * The server last heard from this install over [REFRESH_MS] ago (or never recorded when).
     * Registering again keeps the device's last_seen_at current: the server deletes
     * anonymous devices it has not seen for 180 days.
     */
    private fun stale(): Boolean {
        val at = kv.get(K_SENT_AT)?.toLongOrNull() ?: return true
        val age = now() - at
        return age > REFRESH_MS || age < 0 // a clock set back: refresh rather than wait years
    }

    /**
     * Sends what is pending. Throws a retryable [RezifyException] when the job should run
     * again later; a non-retryable failure (a wrong hash, say) is dropped so it does not loop.
     */
    fun sync(client: RezifyClient, manufacturer: String) {
        val want = desired() ?: return
        if (want.known == known() && !stale()) return
        val id = want.identity
        val owner = owner()
        if (owner != null && owner.first.externalId != id?.externalId) {
            // Before the next user too: their registration may be refused. What was sent is
            // forgotten first: the answer can be lost after the server acted on the call.
            kv.put(nothing(SENT) + ownerValues(owner.first, owner.second))
            val freed = runDroppingPermanent { client.deactivateDevice(owner.first, owner.second) }
            val values = nothing(OWNER).toMutableMap()
            if (!freed) {
                // Refused for good (a hash past its rotation grace): an anonymous registration
                // would not free the device, so the token itself is retired. The caller deletes
                // it at FCM (the server then invalidates it) and registers the new one.
                values[K_RETIRED] = owner.second
                values[K_ROTATE] = "1"
                if (token == owner.second) values[K_TOKEN] = null
            }
            kv.put(values)
            if (!freed) return
        }
        val before = owner()?.second // this user's: another's was freed above
        if (id != null) {
            // Before the call: its answer can be lost after the server acted on it.
            val now = identity
            val hash = if (now?.externalId == id.externalId) now.hash else id.hash
            kv.put(nothing(SENT) + ownerValues(Identity(id.externalId, hash), want.token))
        }
        val sent = runDroppingPermanent {
            client.registerDevice(id, want.token, want.appVersion, manufacturer, installationId)
        }
        if (sent) {
            kv.put(mapOf(K_SENT_TOKEN to want.token, K_SENT_ID to id?.externalId, K_SENT_HASH to id?.hash, K_SENT_VERSION to want.appVersion, K_SENT_AT to now().toString()))
        } else if (id != null) {
            // Nothing changed on the server: this user owns only what they did before.
            kv.put(if (before != null) mapOf(K_OWNER_TOKEN to before) else nothing(OWNER))
        }
    }

    private fun nothing(keys: List<String>) = keys.associateWith<String, String?> { null }

    private fun ownerValues(id: Identity, token: String): Map<String, String?> =
        mapOf(K_OWNER_TOKEN to token, K_OWNER_ID to id.externalId, K_OWNER_HASH to id.hash)

    /** The user the server may hold the device for, and the token it has. */
    private fun owner(): Pair<Identity, String>? {
        identityAt(K_OWNER_ID, K_OWNER_HASH)?.let { id -> kv.get(K_OWNER_TOKEN)?.let { return id to it } }
        // State saved before the owner was recorded.
        return identityAt(K_SENT_ID, K_SENT_HASH)?.let { id -> kv.get(K_SENT_TOKEN)?.let { id to it } }
    }

    private fun runDroppingPermanent(block: () -> Unit): Boolean = try {
        block()
        true
    } catch (e: RezifyException) {
        if (e.retryable) throw e
        false
    }

    private fun desired(): Desired? = token?.let { Desired(it, identity, kv.get(K_APP_VERSION).orEmpty()) }

    private fun known(): Known? = kv.get(K_SENT_TOKEN)?.let {
        Known(it, kv.get(K_SENT_ID), kv.get(K_SENT_VERSION).orEmpty())
    }

    private fun identityAt(idKey: String, hashKey: String): Identity? {
        val id = kv.get(idKey) ?: return null
        val hash = kv.get(hashKey) ?: return null
        return runCatching { Identity(id, hash) }.getOrNull()
    }

    /** Remembers the last opens reported, so a re-created activity does not report twice. */
    fun firstOpen(notificationId: String): Boolean {
        val seen = kv.get(K_OPENS)?.split(',')?.filter { it.isNotEmpty() }.orEmpty()
        if (notificationId in seen) return false
        kv.put(mapOf(K_OPENS to (seen.takeLast(MAX_OPENS - 1) + notificationId).joinToString(",")))
        return true
    }

    internal companion object {
        const val K_APP_KEY = "server.app_key"
        const val K_BASE_URL = "server.base_url"
        const val K_TOKEN = "token"
        const val K_ID = "identity.id"
        const val K_HASH = "identity.hash"
        const val K_APP_VERSION = "app.version"
        const val K_INSTALLATION = "installation.id"
        const val K_SENT_TOKEN = "sent.token"
        const val K_SENT_ID = "sent.id"
        const val K_SENT_HASH = "sent.hash"
        const val K_SENT_VERSION = "sent.version"
        const val K_SENT_AT = "sent.at"
        const val K_OWNER_TOKEN = "owner.token"
        const val K_OWNER_ID = "owner.id"
        const val K_OWNER_HASH = "owner.hash"
        private val SENT = listOf(K_SENT_TOKEN, K_SENT_ID, K_SENT_HASH, K_SENT_VERSION, K_SENT_AT)
        private val OWNER = listOf(K_OWNER_TOKEN, K_OWNER_ID, K_OWNER_HASH)
        const val K_OPENS = "opens.recent"
        const val K_ROTATE = "token.rotate"
        const val K_RETIRED = "token.retired"
        const val MAX_OPENS = 50
        const val REFRESH_MS = 30L * 24 * 60 * 60 * 1000

        private val UUID = Regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

        /** The rezify_nid of a push's data, when it is a well-formed id. */
        fun notificationId(data: Map<String, String?>): String? = data["rezify_nid"]?.takeIf { UUID.matches(it) }
    }
}
