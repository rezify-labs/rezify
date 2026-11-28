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
internal class Registration(private val kv: KeyValue) {
    private data class Known(val token: String, val externalId: String?, val appVersion: String)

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

    fun setAppVersion(version: String) = kv.put(mapOf(K_APP_VERSION to version))

    /** Log in as [identity]: a verified registration moves the token to this user. */
    fun login(identity: Identity) {
        val values = mutableMapOf<String, String?>(K_ID to identity.externalId, K_HASH to identity.hash)
        // Same user, fresh hash (the secret was rotated): logout must use the new one.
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
    fun pending(): Boolean = token != null && desired() != known()

    /**
     * Sends what is pending. Throws a retryable [RezifyException] when the job should run
     * again later; a non-retryable failure (a wrong hash, say) is dropped so it does not loop.
     */
    fun sync(client: RezifyClient, manufacturer: String) {
        val want = desired() ?: return
        val had = known()
        if (want == had) return
        val id = identity
        val sentAs = identityAt(K_SENT_ID, K_SENT_HASH)
        if (id == null && sentAs != null && had != null) {
            // Refused for good (a hash past its rotation grace): an anonymous registration
            // would not free the device, so the token itself is retired. The caller deletes
            // it at FCM (the server then invalidates it) and registers the new one anonymously.
            if (!runDroppingPermanent { client.deactivateDevice(sentAs, had.token) }) {
                kv.put(mapOf(K_TOKEN to null, K_SENT_TOKEN to null, K_SENT_ID to null, K_SENT_HASH to null,
                    K_ROTATE to "1", K_RETIRED to had.token))
                return
            }
            // Forget the whole record, so the anonymous registration is retried if it fails.
            kv.put(mapOf(K_SENT_TOKEN to null, K_SENT_ID to null, K_SENT_HASH to null))
        }
        val sent = runDroppingPermanent {
            client.registerDevice(id, want.token, want.appVersion, manufacturer, installationId)
        }
        if (sent) {
            kv.put(mapOf(K_SENT_TOKEN to want.token, K_SENT_ID to id?.externalId, K_SENT_HASH to id?.hash, K_SENT_VERSION to want.appVersion))
        }
    }

    private fun runDroppingPermanent(block: () -> Unit): Boolean = try {
        block()
        true
    } catch (e: RezifyException) {
        if (e.retryable) throw e
        false
    }

    private fun desired(): Known? = token?.let { Known(it, identity?.externalId, kv.get(K_APP_VERSION).orEmpty()) }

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
        const val K_TOKEN = "token"
        const val K_ID = "identity.id"
        const val K_HASH = "identity.hash"
        const val K_APP_VERSION = "app.version"
        const val K_INSTALLATION = "installation.id"
        const val K_SENT_TOKEN = "sent.token"
        const val K_SENT_ID = "sent.id"
        const val K_SENT_HASH = "sent.hash"
        const val K_SENT_VERSION = "sent.version"
        const val K_OPENS = "opens.recent"
        const val K_ROTATE = "token.rotate"
        const val K_RETIRED = "token.retired"
        const val MAX_OPENS = 50

        private val UUID = Regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

        /** The rezify_nid of a push's data, when it is a well-formed id. */
        fun notificationId(data: Map<String, String?>): String? = data["rezify_nid"]?.takeIf { UUID.matches(it) }
    }
}
