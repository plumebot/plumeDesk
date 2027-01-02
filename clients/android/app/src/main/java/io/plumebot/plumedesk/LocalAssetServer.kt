package io.plumebot.plumedesk

import android.content.res.AssetManager
import android.net.Uri
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketTimeoutException
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException

private const val MAX_HEADER_LINE_BYTES = 8 * 1024
private const val MAX_HEADER_LINES = 100
private const val HEADER_READ_TIMEOUT_MS = 5000

/**
 * Serves embedded assets/www over http://127.0.0.1:<port>/ so WebView has a
 * Secure Context (WebRTC, Clipboard, Gamepad) with a stable origin (preserving
 * localStorage across restarts) while still being allowed to connect to LAN
 * http:// / ws:// servers without Mixed-Content blocks.
 */
class LocalAssetServer(private val assets: AssetManager) {
    private var serverSocket: ServerSocket? = null
    private var pool: ExecutorService? = null

    @Volatile
    private var running = false

    val port: Int
        get() = serverSocket?.localPort ?: 0

    fun start(): Int {
        if (running) return port
        val candidates = intArrayOf(18443, 18444, 18445, 28443, 0)
        var bound: ServerSocket? = null
        var lastErr: IOException? = null
        for (p in candidates) {
            try {
                val ss = ServerSocket()
                ss.reuseAddress = true
                ss.bind(InetSocketAddress(InetAddress.getByName("127.0.0.1"), p), 32)
                bound = ss
                break
            } catch (e: IOException) {
                lastErr = e
            }
        }
        val ss = bound ?: throw (lastErr ?: IOException("Failed to bind LocalAssetServer"))
        serverSocket = ss
        val exec = Executors.newFixedThreadPool(8)
        pool = exec
        running = true
        Thread({
            while (running) {
                val sock = try {
                    ss.accept()
                } catch (_: Exception) {
                    if (!running) break
                    continue
                }
                try {
                    exec.execute { handleClient(sock) }
                } catch (_: RejectedExecutionException) {
                    try {
                        sock.close()
                    } catch (_: Exception) {
                    }
                    break
                }
            }
        }, "plume-local-assets").apply { isDaemon = true; start() }
        return ss.localPort
    }

    fun stop() {
        running = false
        try {
            serverSocket?.close()
        } catch (_: Exception) {
        }
        serverSocket = null
        pool?.shutdownNow()
        pool = null
    }

    private fun readLineBounded(
        input: InputStream,
        maxBytes: Int,
        deadlineNanos: Long,
        sock: Socket,
    ): String? {
        val buf = ByteArrayOutputStream(256)
        var sawAny = false
        var totalRead = 0
        while (true) {
            val remainingMs = ((deadlineNanos - System.nanoTime()) / 1_000_000L).toInt()
            if (remainingMs <= 0) {
                throw SocketTimeoutException("Request header read timeout")
            }
            sock.soTimeout = remainingMs
            val b = input.read()
            if (b == -1) {
                return if (sawAny) buf.toString(Charsets.US_ASCII.name()) else null
            }
            sawAny = true
            totalRead++
            if (b == '\n'.code) {
                break
            }
            if (totalRead > maxBytes + 2) {
                throw IOException("Request header line too large")
            }
            if (b == '\r'.code) {
                continue
            }
            if (buf.size() >= maxBytes) {
                throw IOException("Request header line too large")
            }
            buf.write(b)
        }
        return buf.toString(Charsets.US_ASCII.name())
    }

    private fun handleClient(sock: Socket) {
        try {
            sock.use { s ->
                val deadlineNanos = System.nanoTime() + HEADER_READ_TIMEOUT_MS * 1_000_000L
                s.soTimeout = HEADER_READ_TIMEOUT_MS
                val input = BufferedInputStream(s.getInputStream(), 2048)
                val reqLine = try {
                    readLineBounded(input, MAX_HEADER_LINE_BYTES, deadlineNanos, s)
                } catch (_: SocketTimeoutException) {
                    return
                } catch (_: IOException) {
                    val out = s.getOutputStream()
                    val resp = "HTTP/1.1 431 Request Header Fields Too Large\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                    out.write(resp.toByteArray(Charsets.US_ASCII))
                    out.flush()
                    return
                } ?: return
                // Drain remaining request headers before responding so close() never triggers TCP RST.
                var headerLines = 0
                while (headerLines < MAX_HEADER_LINES) {
                    val line = try {
                        readLineBounded(input, MAX_HEADER_LINE_BYTES, deadlineNanos, s)
                    } catch (_: SocketTimeoutException) {
                        return
                    } catch (_: IOException) {
                        val out = s.getOutputStream()
                        val resp = "HTTP/1.1 431 Request Header Fields Too Large\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                        out.write(resp.toByteArray(Charsets.US_ASCII))
                        out.flush()
                        return
                    } ?: break
                    if (line.isEmpty()) break
                    headerLines++
                }

                val parts = reqLine.split(" ")
                if (parts.size < 2) return
                val method = parts[0].uppercase()
                val out = s.getOutputStream()
                if (method != "GET" && method != "HEAD") {
                    val resp = "HTTP/1.1 405 Method Not Allowed\r\nAllow: GET, HEAD\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                    out.write(resp.toByteArray(Charsets.US_ASCII))
                    out.flush()
                    try { s.shutdownOutput() } catch (_: Exception) {}
                    return
                }

                val rawPath = parts[1].substringBefore("?").substringBefore("#")
                val decoded = try {
                    Uri.decode(rawPath) ?: rawPath
                } catch (_: Exception) {
                    rawPath
                }
                val rel = normalizeAssetPath(decoded)

                val (bytes, contentType) = readAssetOrFallback(rel)
                if (bytes == null) {
                    val resp = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                    out.write(resp.toByteArray(Charsets.US_ASCII))
                } else {
                    val cacheControl = if (rel.startsWith("assets/")) {
                        "public, max-age=31536000, immutable"
                    } else {
                        "no-cache"
                    }
                    val header = "HTTP/1.1 200 OK\r\n" +
                        "Content-Type: $contentType\r\n" +
                        "Content-Length: ${bytes.size}\r\n" +
                        "Cache-Control: $cacheControl\r\n" +
                        "Connection: close\r\n\r\n"
                    out.write(header.toByteArray(Charsets.US_ASCII))
                    if (method == "GET") {
                        out.write(bytes)
                    }
                }
                out.flush()
                try { s.shutdownOutput() } catch (_: Exception) {}
            }
        } catch (_: IOException) {
        }
    }

    private fun normalizeAssetPath(decoded: String): String {
        if (decoded.contains('\u0000') || decoded.contains('\\')) {
            return "index.html"
        }
        val cleanParts = mutableListOf<String>()
        for (seg in decoded.split('/')) {
            if (seg.isEmpty() || seg == ".") continue
            if (seg == "..") return "index.html"
            cleanParts.add(seg)
        }
        return if (cleanParts.isEmpty()) "index.html" else cleanParts.joinToString("/")
    }

    private fun readAssetOrFallback(rel: String): Pair<ByteArray?, String> {
        try {
            assets.open("www/$rel").use { return it.readBytes() to guessMime(rel) }
        } catch (_: Exception) {
        }
        // Only fall back to index.html for extension-less SPA routes; return 404 for missing static assets.
        val lastSeg = rel.substringAfterLast('/')
        if (lastSeg.contains('.')) {
            return null to "text/plain"
        }
        return try {
            assets.open("www/index.html").use { it.readBytes() to "text/html; charset=utf-8" }
        } catch (_: Exception) {
            null to "text/plain"
        }
    }

    private fun guessMime(path: String): String = when {
        path.endsWith(".html", true) -> "text/html; charset=utf-8"
        path.endsWith(".js", true) || path.endsWith(".mjs", true) -> "application/javascript; charset=utf-8"
        path.endsWith(".css", true) -> "text/css; charset=utf-8"
        path.endsWith(".json", true) -> "application/json; charset=utf-8"
        path.endsWith(".webmanifest", true) -> "application/manifest+json; charset=utf-8"
        path.endsWith(".svg", true) -> "image/svg+xml"
        path.endsWith(".png", true) -> "image/png"
        path.endsWith(".jpg", true) || path.endsWith(".jpeg", true) -> "image/jpeg"
        path.endsWith(".webp", true) -> "image/webp"
        path.endsWith(".gif", true) -> "image/gif"
        path.endsWith(".ico", true) -> "image/x-icon"
        path.endsWith(".wasm", true) -> "application/wasm"
        path.endsWith(".woff2", true) -> "font/woff2"
        path.endsWith(".woff", true) -> "font/woff"
        path.endsWith(".ttf", true) -> "font/ttf"
        path.endsWith(".otf", true) -> "font/otf"
        else -> "application/octet-stream"
    }
}
