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

class PlumeBridge(
    private val activity: MainActivity,
    private val webView: WebView,
    private val trustedHosts: ConcurrentHashMap.KeySetView<String, Boolean>,
) {
    @JavascriptInterface
    fun getVersion(): String = BuildConfig.VERSION_NAME

    @JavascriptInterface
    fun setOrientation(mode: String) {
        activity.runOnUiThread {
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
            val ctrl = WindowInsetsControllerCompat(activity.window, webView)
            if (enabled) {
                WindowCompat.setDecorFitsSystemWindows(activity.window, false)
                ctrl.hide(WindowInsetsCompat.Type.systemBars())
                ctrl.systemBarsBehavior =
                    WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
            } else {
                WindowCompat.setDecorFitsSystemWindows(activity.window, true)
                ctrl.show(WindowInsetsCompat.Type.systemBars())
            }
        }
    }

    @JavascriptInterface
    fun setKeepScreenOn(enabled: Boolean) {
        activity.runOnUiThread {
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
        activity.runOnUiThread {
            try {
                activity.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
            } catch (_: Exception) {
            }
        }
    }

    @JavascriptInterface
    fun copyText(text: String) {
        val cm = activity.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        cm.setPrimaryClip(ClipData.newPlainText("PlumeDesk", text))
    }

    @JavascriptInterface
    fun downloadAndInstallAPK(url: String, expectedSha256: String) {
        Thread({
            try {
                emitProgress("downloading", 0, "正在下载 APK...")
                val updDir = File(activity.cacheDir, "updates").apply { mkdirs() }
                val apkFile = File(updDir, "plumedesk-update.apk")
                if (apkFile.exists()) apkFile.delete()

                val conn = (URL(url).openConnection() as HttpURLConnection).apply {
                    connectTimeout = 15000
                    readTimeout = 60000
                    instanceFollowRedirects = true
                }
                if (conn.responseCode != HttpURLConnection.HTTP_OK) {
                    emitProgress("error", 0, "下载失败: HTTP ${conn.responseCode}")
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
                            if (n <= 0) break
                            output.write(buf, 0, n)
                            digest.update(buf, 0, n)
                            downloaded += n
                            if (total > 0) {
                                val pct = ((downloaded * 90) / total).toInt()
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
                val exp = expectedSha256.trim().lowercase()
                if (exp.isNotEmpty() && actualSha != exp) {
                    apkFile.delete()
                    emitProgress("error", 0, "SHA-256 校验失败，已取消安装")
                    return@Thread
                }

                emitProgress("applying", 98, "正在调起系统安装器...")
                activity.runOnUiThread {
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
                }
            } catch (e: Exception) {
                emitProgress("error", 0, "更新失败: ${e.message ?: "未知错误"}")
            }
        }, "plume-apk-updater").start()
    }

    private fun emitProgress(stage: String, percent: Int, message: String) {
        val obj = JSONObject().apply {
            put("stage", stage)
            put("percent", percent)
            put("message", message)
        }
        val js = "window.__plumeOnUpdateProgress && window.__plumeOnUpdateProgress($obj);"
        activity.runOnUiThread {
            webView.evaluateJavascript(js, null)
        }
    }
}
