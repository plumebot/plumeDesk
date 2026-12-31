package io.plumebot.plumedesk

import android.content.res.AssetManager
import java.io.BufferedReader
import java.io.InputStreamReader
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URLDecoder
import java.util.concurrent.Executors

/**
 * Serves embedded assets/www over http://127.0.0.1:<port>/ so WebView has a
 * Secure Context (WebRTC, Clipboard, Gamepad) while still being allowed to
 * connect to LAN http:// / ws:// servers without Mixed-Content blocks.
 */
class LocalAssetServer(private val assets: AssetManager) {
    private var serverSocket: ServerSocket? = null
    private val pool = Executors.newCachedThreadPool()

    @Volatile
    private var running = false

    val port: Int
        get() = serverSocket?.localPort ?: 0

    fun start(): Int {
        if (running) return port
        val ss = ServerSocket(0, 32, InetAddress.getByName("127.0.0.1"))
        serverSocket = ss
        running = true
        Thread({
            while (running) {
                try {
                    val sock = ss.accept()
                    pool.execute { handleClient(sock) }
                } catch (_: Exception) {
                    if (!running) break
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
        pool.shutdownNow()
    }

    private fun handleClient(sock: Socket) {
        sock.use { s ->
            s.soTimeout = 5000
            val reader = BufferedReader(InputStreamReader(s.getInputStream()))
            val reqLine = reader.readLine() ?: return
            val parts = reqLine.split(" ")
            if (parts.size < 2) return
            val rawPath = parts[1].substringBefore("?")
            val decoded = try {
                URLDecoder.decode(rawPath, "UTF-8")
            } catch (_: Exception) {
                rawPath
            }
            var rel = decoded.trimStart('/')
            if (rel.isEmpty() || rel.contains("..")) rel = "index.html"

            val (bytes, contentType) = readAssetOrFallback(rel)
            val out = s.getOutputStream()
            if (bytes == null) {
                val resp = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                out.write(resp.toByteArray(Charsets.US_ASCII))
            } else {
                val header = "HTTP/1.1 200 OK\r\n" +
                    "Content-Type: $contentType\r\n" +
                    "Content-Length: ${bytes.size}\r\n" +
                    "Cache-Control: no-cache\r\n" +
                    "Connection: close\r\n\r\n"
                out.write(header.toByteArray(Charsets.US_ASCII))
                out.write(bytes)
            }
            out.flush()
        }
    }

    private fun readAssetOrFallback(rel: String): Pair<ByteArray?, String> {
        try {
            assets.open("www/$rel").use { return it.readBytes() to guessMime(rel) }
        } catch (_: Exception) {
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
        path.endsWith(".svg", true) -> "image/svg+xml"
        path.endsWith(".png", true) -> "image/png"
        path.endsWith(".woff2", true) -> "font/woff2"
        path.endsWith(".woff", true) -> "font/woff"
        else -> "application/octet-stream"
    }
}
