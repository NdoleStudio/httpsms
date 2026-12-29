package com.httpsms

import android.content.Context
import com.httpsms.Constants.Companion.MAX_MMS_ATTACHMENT_SIZE
import okhttp3.MediaType
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import timber.log.Timber
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.URI
import java.net.URL


enum class ReceiveResult {
    SUCCESS,
    CLIENT_ERROR,
    RETRYABLE_ERROR
}

class HttpSmsApiService private constructor(
    private val apiKey: String,
    private val baseURL: URI,
    allowed: () -> Boolean,
    rejected: () -> Unit
) {
    private val apiKeyHeader = "x-api-key"
    private val clientVersionHeader = "X-Client-Version"
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()
    private val client = sharedClient.newBuilder().addInterceptor { chain ->
        if (!allowed()) throw IOException("Cloud session no longer active")
        val request = chain.request()
        val response = chain.proceed(request)
        if (request.header(apiKeyHeader) != null && response.code in setOf(401, 403)) rejected()
        response
    }.build()

    companion object {
        private val sharedClient = OkHttpClient()

        fun create(
            context: Context,
            sessionId: String? = CloudSession.id(context),
            permitted: () -> Boolean = { true }
        ): HttpSmsApiService {
            val app = context.applicationContext
            return synchronized(CloudSession) {
                HttpSmsApiService(
                    Settings.getApiKeyOrDefault(app), Settings.getServerUrlOrDefault(app),
                    { CloudSession.accepts(app, sessionId) && CloudSession.enabled(app) && permitted() },
                    { CloudSession.reject(app, sessionId) }
                )
            }
        }

        internal fun registration(config: CloudConfig, allowed: () -> Boolean) =
            HttpSmsApiService(config.key, config.server, allowed) {}

        fun classifyReceiveStatusCode(statusCode: Int): ReceiveResult {
            return when (statusCode) {
                in 200..299 -> ReceiveResult.SUCCESS
                in 400..499 -> ReceiveResult.CLIENT_ERROR
                else -> ReceiveResult.RETRYABLE_ERROR
            }
        }
    }

    fun getOutstandingMessage(messageID: String): Message? {
        val request: Request = Request.Builder()
            .url(resolveURL("/v1/messages/outstanding?message_id=${messageID}"))
            .header(apiKeyHeader, apiKey)
            .header(clientVersionHeader, BuildConfig.VERSION_NAME)
            .build()

        val response = client.newCall(request).execute()
        if (response.isSuccessful) {
            val payload = ResponseMessage.fromJson(response.body!!.string())?.data
            if (payload == null) {
                response.close()
                Timber.e("cannot decode payload")
                return null
            }
            response.close()
            return payload
        }

        Timber.e("invalid response with code [${response.code}]")
        response.close()
        return null
    }

    fun sendDeliveredEvent(messageId: String, timestamp: String): Boolean {
        return sendEvent(messageId, "DELIVERED", timestamp)
    }

    fun sendSentEvent(messageId: String, timestamp: String): Boolean {
        return sendEvent(messageId, "SENT", timestamp)
    }

    fun sendFailedEvent(messageId: String, timestamp: String, reason: String): Boolean {
        return sendEvent(messageId, "FAILED", timestamp, reason)
    }

    fun receive(requestPayload: ReceivedMessageRequest): Boolean {
        return receiveWithResult(requestPayload) != ReceiveResult.RETRYABLE_ERROR
    }

    fun receiveWithResult(requestPayload: ReceivedMessageRequest): ReceiveResult {
        val body = com.beust.klaxon.Klaxon().toJsonString(requestPayload)

        val request: Request = Request.Builder()
            .url(resolveURL("/v1/messages/receive"))
            .post(body.toRequestBody(jsonMediaType))
            .header(apiKeyHeader, apiKey)
            .header(clientVersionHeader, BuildConfig.VERSION_NAME)
            .build()

        val response = try {
            client.newCall(request).execute()
        } catch (e: Exception) {
            Timber.e("Could not forward incoming message")
            return ReceiveResult.RETRYABLE_ERROR
        }

        val result = classifyReceiveStatusCode(response.code)
        if (result != ReceiveResult.SUCCESS) {
            Timber.e("Receive failed: ${response.code}")
            response.close()
            return result
        }

        response.close()
        Timber.i("received message stored successfully")
        return ReceiveResult.SUCCESS
    }

    fun sendMissedCallEvent(sim: String, from: String, to: String, timestamp: String): Boolean {
        if (SmsAccess.play) return false
        val body = """
            {
              "sim": "$sim",
              "from": "$from",
              "timestamp": "$timestamp",
              "to": "$to"
            }
        """.trimIndent()

        val request: Request = Request.Builder()
            .url(resolveURL("/v1/messages/calls/missed"))
            .post(body.toRequestBody(jsonMediaType))
            .header(apiKeyHeader, apiKey)
            .header(clientVersionHeader, BuildConfig.VERSION_NAME)
            .build()

        val response = client.newCall(request).execute()
        if (!response.isSuccessful) {
            Timber.e("Call event failed: ${response.code}")
            response.close()
            return response.code in 400..499
        }

        response.close()
        return true
    }

    fun storeHeartbeat(phoneNumbers: Array<String>, charging: Boolean): Boolean {
        val body = """
            {
              "charging": $charging,
              "phone_numbers": ${phoneNumbers.joinToString(prefix = "[", postfix = "]") { "\"$it\"" }}
            }
        """.trimIndent()

        val request: Request = Request.Builder()
            .url(resolveURL("/v1/heartbeats"))
            .post(body.toRequestBody(jsonMediaType))
            .header(apiKeyHeader, apiKey)
            .header(clientVersionHeader, BuildConfig.VERSION_NAME)
            .build()

        val response = client.newCall(request).execute()
        if (!response.isSuccessful) {
            Timber.e("Heartbeat failed: ${response.code}")
            response.close()
            return false
        }

        response.close()
        return true
    }

    fun InputStream.copyToWithLimit(
        out: OutputStream,
        limit: Long,
        bufferSize: Int = DEFAULT_BUFFER_SIZE
    ): Long {
        var bytesCopied: Long = 0
        val buffer = ByteArray(bufferSize)
        var bytes = read(buffer)

        while (bytes >= 0) {
            bytesCopied += bytes

            if (bytesCopied > limit) {
                throw IOException("Download aborted: File exceeded maximum allowed size of $limit bytes.")
            }

            out.write(buffer, 0, bytes)
            bytes = read(buffer)
        }
        return bytesCopied
    }

    fun downloadAttachment(context: Context, urlString: String, messageId: String, attachmentIndex: Int): Pair<File?, MediaType?> {
        val request = Request.Builder().url(urlString).build()

        try {
            client.newCall(request).execute().use { response ->
                if (!response.isSuccessful) {
                    Timber.e("Failed to download attachment: ${response.code}")
                    return Pair(null, null)
                }

                val body = response.body
                val contentLength = body.contentLength()
                if (contentLength > MAX_MMS_ATTACHMENT_SIZE) {
                    Timber.e("Attachment is too large ($contentLength bytes).")
                    return Pair(null, null)
                }

                val mmsDir = File(context.cacheDir, "mms_attachments")
                if (!mmsDir.exists()) {
                    mmsDir.mkdirs()
                }

                val tempFile = File(mmsDir, "mms_${messageId}_$attachmentIndex")
                val inputStream = body.byteStream()
                FileOutputStream(tempFile).use { outputStream ->
                    inputStream.use { input ->
                        input.copyToWithLimit(outputStream, MAX_MMS_ATTACHMENT_SIZE)
                    }
                }

                return Pair(tempFile, body.contentType())
            }
        } catch (e: Exception) {
            Timber.e("Could not download attachment")
            return Pair(null, null)
        }
    }

    private fun sendEvent(messageId: String, event: String, timestamp: String, reason: String? = null): Boolean {
        var reasonString = "null"
        if (reason != null) {
            reasonString = "\"$reason\""
        }

        val body = """
            {
              "event_name": "$event",
              "reason": $reasonString,
              "timestamp": "$timestamp"
            }
        """.trimIndent()

        val request: Request = Request.Builder()
            .url(resolveURL("/v1/messages/${messageId}/events"))
            .post(body.toRequestBody(jsonMediaType))
            .header(apiKeyHeader, apiKey)
            .header(clientVersionHeader, BuildConfig.VERSION_NAME)
            .build()

        val response = client.newCall(request).execute()
        if (response.code == 404) {
            response.close()
            Timber.i( "[$event] event sent successfully but message with ID [$messageId] has been deleted" )
            return true
        }

        if (!response.isSuccessful) {
            Timber.e("Status update failed: ${response.code}")
            response.close()
            return false
        }

        response.close()
        Timber.i( "[$event] event sent successfully for message with ID [$messageId]" )
        return true
    }

    internal fun updateFcmToken(phoneNumber: String, sim: String, fcmToken: String): Triple<Phone?, String?, String?> {
        if (!AccessPolicy.validKey(apiKey)) return Triple(null, "Invalid API key", null)
        val body = """
            {
              "fcm_token": "$fcmToken",
              "phone_number": "$phoneNumber",
              "sim": "$sim"
            }
        """.trimIndent()

        try {
            val request = Request.Builder()
                .url(resolveURL("/v1/phones/fcm-token"))
                .put(body.toRequestBody(jsonMediaType))
                .header(apiKeyHeader, apiKey)
                .header(clientVersionHeader, BuildConfig.VERSION_NAME)
                .build()
            client.newCall(request).execute().use { response ->
                if (!response.isSuccessful) {
                    if (response.code in 400..499 && response.code !in setOf(408, 429)) {
                        return Triple(null, "Registration rejected", null)
                    }
                    return Triple(null, null, "Registration unavailable")
                }
                val payload = ResponsePhone.fromJson(response.body.string())?.data
                return Triple(payload, null, null)
            }
        } catch (_: IllegalArgumentException) {
            return Triple(null, "Invalid registration details", null)
        } catch (ex: Exception) {
            return Triple(null, null, "Registration unavailable")
        }
    }

    private fun resolveURL(path: String): URL {
        return baseURL.resolve(baseURL.path + path).toURL()
    }
}
