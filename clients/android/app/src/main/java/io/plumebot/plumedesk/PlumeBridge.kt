package io.plumebot.plumedesk

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.ActivityInfo
import android.net.Uri
import android.os.Build
import android.provider.Settings
import android.view.WindowManager
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.core.content.FileProvider
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.security.MessageDigest
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean

class PlumeBridge(
    private val activity: MainActivity,
    private val webView: WebView,
    private val trustedHosts: ConcurrentHashMap.KeySetView<String, Boolean>,
) {
    private val updating = AtomicBoolean(false)
    private val sha256Regex = Regex("^[a-fA-F0-9]{64}$")

    @JavascriptInterface
    fun getVersion(): String = BuildConfig.VERSION_NAME

    @JavascriptInterface
    fun setOrientation(mode: String) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            activity.requestedOrientation = if (mode == "landscape") {
                ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
            } else {
                ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
            }
        }
    }

    @JavascriptInterface
    fun setImmersive(enabled: Boolean) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            val ctrl = WindowInsetsControllerCompat(activity.window, webView)
            WindowCompat.setDecorFitsSystemWindows(activity.window, false)
            if (enabled) {
                ctrl.hide(WindowInsetsCompat.Type.systemBars())
                ctrl.systemBarsBehavior =
                    WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
            } else {
                ctrl.show(WindowInsetsCompat.Type.systemBars())
            }
            activity.setImmersiveState(enabled)
        }
    }

    @JavascriptInterface
    fun setKeepScreenOn(enabled: Boolean) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            if (enabled) {
                activity.window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
            } else {
                activity.window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
            }
        }
    }

    @JavascriptInterface
    fun trustCertHost(host: String, allow: Boolean) {
        val h = host.trim().lowercase()
        if (h.isEmpty()) return
        if (allow) trustedHosts.add(h) else trustedHosts.remove(h)
    }

    @JavascriptInterface
    fun openExternal(url: String) {
        val uri = try {
            Uri.parse(url.trim())
        } catch (_: Exception) {
            return
        }
        val scheme = uri.scheme?.lowercase()
        if (scheme != "http" && scheme != "https") return
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            try {
                activity.startActivity(Intent(Intent.ACTION_VIEW, uri))
            } catch (_: Exception) {
            }
        }
    }

    @JavascriptInterface
    fun copyText(text: String) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            try {
                val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                cm.setPrimaryClip(ClipData.newPlainText("PlumeDesk", text))
            } catch (_: Exception) {
            }
        }
    }

    private fun openHttpsConnection(rawUrl: String): HttpURLConnection {
        var current = rawUrl.trim()
        for (hop in 0 until 5) {
            val u = URL(current)
            if (!u.protocol.equals("https", true)) {
                throw SecurityException("更新包下载地址必须使用 HTTPS 协议")
            }
            val conn = (u.openConnection() as HttpURLConnection).apply {
                connectTimeout = 15000
                readTimeout = 60000
                instanceFollowRedirects = false
            }
            val code = conn.responseCode
            if (code == 301 || code == 302 || code == 303 || code == 307 || code == 308) {
                val loc = conn.getHeaderField("Location")
                conn.disconnect()
                if (loc.isNullOrBlank()) {
                    throw java.io.IOException("重定向缺少 Location 头")
                }
                current = URL(u, loc).toString()
                continue
            }
            return conn
        }
        throw java.io.IOException("重定向次数过多")
    }

    @JavascriptInterface
    fun downloadAndInstallAPK(url: String, expectedSha256: String) {
        val cleanUrl = url.trim()
        val exp = expectedSha256.trim().lowercase()
        if (!cleanUrl.startsWith("https://", ignoreCase = true)) {
            emitProgress("error", 0, "更新包下载地址必须使用 HTTPS 协议")
            return
        }
        if (!sha256Regex.matches(exp)) {
            emitProgress("error", 0, "更新包缺少有效的 SHA-256 校验值，已取消安装")
            return
        }
        if (!updating.compareAndSet(false, true)) {
            emitProgress("error", 0, "正在下载更新包，请勿重复操作")
            return
        }

        Thread({
            var conn: HttpURLConnection? = null
            try {
                emitProgress("downloading", 0, "正在下载 APK...")
                val updDir = File(activity.cacheDir, "updates").apply { mkdirs() }
                val apkFile = File(updDir, "plumedesk-update.apk")
                if (apkFile.exists()) apkFile.delete()

                conn = openHttpsConnection(cleanUrl)
                val status = conn.responseCode
                if (status != HttpURLConnection.HTTP_OK) {
                    emitProgress("error", 0, "下载失败: HTTP $status")
                    return@Thread
                }
                val total = conn.contentLengthLong
                val digest = MessageDigest.getInstance("SHA-256")
                var downloaded = 0L
                var lastPct = -1

                conn.inputStream.use { input ->
                    FileOutputStream(apkFile).use { output ->
                        val buf = ByteArray(32 * 1024)
                        while (true) {
                            val n = input.read(buf)
                            if (n == -1) break
                            if (n == 0) continue
                            output.write(buf, 0, n)
                            digest.update(buf, 0, n)
                            downloaded += n
                            if (total > 0) {
                                val pct = ((downloaded * 90) / total).toInt().coerceIn(0, 90)
                                if (pct >= lastPct + 5 || pct == 90) {
                                    lastPct = pct
                                    emitProgress("downloading", pct, "正在下载 APK...")
                                }
                            }
                        }
                    }
                }

                emitProgress("verifying", 94, "正在校验 SHA-256...")
                val actualSha = digest.digest().joinToString("") { "%02x".format(it) }
                if (actualSha != exp) {
                    apkFile.delete()
                    emitProgress("error", 0, "SHA-256 校验失败，已取消安装")
                    return@Thread
                }

                emitProgress("applying", 98, "正在调起系统安装器...")
                activity.runOnUiThread {
                    if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
                    try {
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O &&
                            !activity.packageManager.canRequestPackageInstalls()
                        ) {
                            val permIntent = Intent(
                                Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                                Uri.parse("package:${activity.packageName}"),
                            )
                            activity.startActivity(permIntent)
                            emitProgress("done", 100, "请在系统设置允许安装未知应用后重试")
                            return@runOnUiThread
                        }
                        val uri = FileProvider.getUriForFile(
                            activity,
                            "${activity.packageName}.fileprovider",
                            apkFile,
                        )
                        val intent = Intent(Intent.ACTION_VIEW).apply {
                            setDataAndType(uri, "application/vnd.android.package-archive")
                            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                        }
                        activity.startActivity(intent)
                        emitProgress("done", 100, "已调起安装器")
                    } catch (e: Exception) {
                        emitProgress("error", 0, "调起安装器失败: ${e.message ?: "未知错误"}")
                    }
                }
            } catch (e: Exception) {
                emitProgress("error", 0, "更新失败: ${e.message ?: "未知错误"}")
            } finally {
                try {
                    conn?.disconnect()
                } catch (_: Exception) {
                }
                updating.set(false)
            }
        }, "plume-apk-updater").start()
    }

    private fun emitProgress(stage: String, percent: Int, message: String) {
        val obj = JSONObject().apply {
            put("stage", stage)
            put("percent", percent)
            put("message", message)
        }.toString()
            .replace("\u2028", "\\u2028")
            .replace("\u2029", "\\u2029")
        val js = "window.__plumeOnUpdateProgress && window.__plumeOnUpdateProgress($obj);"
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            try {
                webView.evaluateJavascript(js, null)
            } catch (_: Exception) {
            }
        }
    }
}
