package io.plumebot.plumedesk

import android.content.ClipData
import android.content.ClipboardManager
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.ActivityInfo
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import android.provider.Settings
import android.util.Base64
import android.view.WindowManager
import android.view.inputmethod.InputMethodManager
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.core.content.FileProvider
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.security.MessageDigest
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CountDownLatch
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.Semaphore
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

private const val NATIVE_DOWNLOAD_BUFFER_BYTES = 256 * 1024

private data class NativeDownloadSession(
    val id: String,
    val filename: String,
    val tempFile: File,
    val out: BufferedOutputStream,
    val digest: MessageDigest,
    val executor: ExecutorService,
    val inFlight: Semaphore = Semaphore(8),
    val cancelled: AtomicBoolean = AtomicBoolean(false),
    val failed: AtomicBoolean = AtomicBoolean(false),
    val failError: AtomicReference<String?> = AtomicReference(null),
    var written: Long = 0L,
)

class PlumeBridge(
    private val activity: MainActivity,
    private val webView: WebView,
    private val trustedHosts: ConcurrentHashMap.KeySetView<String, Boolean>,
) {
    private val updating = AtomicBoolean(false)
    @Volatile
    private var lastUpdateStage = "downloading"
    @Volatile
    private var lastUpdatePercent = 0
    @Volatile
    private var lastUpdateMessage = "准备下载..."
    @Volatile
    private var pendingInstallAfterPermission = false
    @Volatile
    private var pendingExpectedSha256 = ""
    @Volatile
    private var lastTargetVersion = ""
    private val sha256Regex = Regex("^[a-fA-F0-9]{64}$")
    private val safeIdRegex = Regex("^[A-Za-z0-9_-]{1,64}$")
    private val downloads = ConcurrentHashMap<String, NativeDownloadSession>()

    @JavascriptInterface
    fun getVersion(): String = BuildConfig.VERSION_NAME

    @JavascriptInterface
    fun setOrientation(mode: String) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            activity.requestedOrientation = when (mode) {
                "landscape" -> ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE
                "portrait_lock" -> ActivityInfo.SCREEN_ORIENTATION_SENSOR_PORTRAIT
                else -> ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
            }
        }
    }

    @JavascriptInterface
    fun hideSoftKeyboard() {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            try {
                val imm = activity.getSystemService(Context.INPUT_METHOD_SERVICE) as InputMethodManager
                imm.hideSoftInputFromWindow(webView.windowToken, 0)
            } catch (_: Exception) {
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

    private fun openHttpsConnection(rawUrl: String, connTimeoutMs: Int = 15000, readTimeoutMs: Int = 60000): HttpURLConnection {
        var current = rawUrl.trim()
        for (hop in 0 until 6) {
            val u = URL(current)
            if (!u.protocol.equals("https", true)) {
                throw SecurityException("更新包下载地址必须使用 HTTPS 协议")
            }
            val conn = (u.openConnection() as HttpURLConnection).apply {
                connectTimeout = connTimeoutMs
                readTimeout = readTimeoutMs
                instanceFollowRedirects = false
                setRequestProperty("User-Agent", "PlumeDesk-Android-Updater")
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

    private fun fetchSingleManifest(rawUrl: String): String {
        val u = rawUrl.trim()
        val withTs = if (u.contains("?")) "$u&t=${System.currentTimeMillis()}" else "$u?t=${System.currentTimeMillis()}"
        var conn: HttpURLConnection? = null
        try {
            conn = openHttpsConnection(withTs, connTimeoutMs = 8000, readTimeoutMs = 10000)
            val status = conn.responseCode
            if (status != HttpURLConnection.HTTP_OK) {
                throw java.io.IOException("HTTP $status")
            }
            val text = conn.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
            val parsed = JSONObject(text)
            if (parsed.optString("version").isBlank()) {
                throw java.io.IOException("更新清单缺少 version 字段")
            }
            return text
        } finally {
            try { conn?.disconnect() } catch (_: Exception) {}
        }
    }

    @JavascriptInterface
    fun fetchUpdateManifest(urlsJson: String): String {
        return try {
            val arr = JSONArray(urlsJson)
            val urls = mutableListOf<String>()
            val seen = mutableSetOf<String>()
            for (i in 0 until arr.length()) {
                val u = arr.optString(i).trim()
                if (u.startsWith("https://", ignoreCase = true) && seen.add(u)) {
                    urls.add(u)
                }
            }
            if (urls.isEmpty()) {
                return JSONObject().put("ok", false).put("error", "没有有效的 HTTPS 更新清单地址").toString()
            }

            // Race first 2 URLs concurrently for fast VPN/mainland resolution.
            val raceList = urls.take(2)
            val winner = AtomicReference<Pair<String, String>?>(null)
            val lastErr = AtomicReference<String>("无法拉取更新清单")
            val latch = CountDownLatch(1)
            val remaining = java.util.concurrent.atomic.AtomicInteger(raceList.size)

            for (u in raceList) {
                Thread({
                    try {
                        val body = fetchSingleManifest(u)
                        if (winner.compareAndSet(null, Pair(body, u))) {
                            latch.countDown()
                        }
                    } catch (e: Exception) {
                        lastErr.set(e.message ?: "网络请求失败")
                    } finally {
                        if (remaining.decrementAndGet() == 0) {
                            latch.countDown()
                        }
                    }
                }, "plume-manifest-race").start()
            }
            latch.await(12, TimeUnit.SECONDS)
            winner.get()?.let { (body, usedUrl) ->
                return JSONObject().put("ok", true).put("body", body).put("usedUrl", usedUrl).toString()
            }

            // Sequentially try remaining mirror candidates.
            for (i in raceList.size until urls.size) {
                try {
                    val body = fetchSingleManifest(urls[i])
                    return JSONObject().put("ok", true).put("body", body).put("usedUrl", urls[i]).toString()
                } catch (e: Exception) {
                    lastErr.set(e.message ?: "网络请求失败")
                }
            }
            JSONObject().put("ok", false).put("error", lastErr.get()).toString()
        } catch (e: Exception) {
            JSONObject().put("ok", false).put("error", e.message ?: "获取更新清单失败").toString()
        }
    }

    @JavascriptInterface
    fun fetchUpdateManifestAsync(reqId: String, urlsJson: String) {
        Thread({
            val resultJson = fetchUpdateManifest(urlsJson)
            val js = "window.__plumeOnManifestResult && window.__plumeOnManifestResult(${JSONObject.quote(reqId)}, ${JSONObject.quote(resultJson)});"
            activity.runOnUiThread {
                if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
                try {
                    webView.evaluateJavascript(js, null)
                } catch (_: Exception) {
                }
            }
        }, "plume-manifest-async").start()
    }

    private fun updateApkFile(): File {
        val updDir = File(activity.cacheDir, "updates").apply { mkdirs() }
        return File(updDir, "plumedesk-update.apk")
    }

    private fun updateShaFile(): File {
        val updDir = File(activity.cacheDir, "updates").apply { mkdirs() }
        return File(updDir, "plumedesk-update.sha256")
    }

    private fun updateMetaFile(): File {
        val updDir = File(activity.cacheDir, "updates").apply { mkdirs() }
        return File(updDir, "plumedesk-update.meta")
    }

    private fun clearCachedUpdateFiles() {
        try { updateApkFile().delete() } catch (_: Exception) {}
        try { updateShaFile().delete() } catch (_: Exception) {}
        try { updateMetaFile().delete() } catch (_: Exception) {}
    }

    private fun pruneInstalledUpdateCache() {
        val metaFile = updateMetaFile()
        if (!metaFile.exists()) return
        try {
            val obj = JSONObject(metaFile.readText(Charsets.UTF_8))
            val targetVer = obj.optString("version").trim().removePrefix("v").removePrefix("V")
            val curVer = BuildConfig.VERSION_NAME.trim().removePrefix("v").removePrefix("V")
            if (targetVer.isNotEmpty() && targetVer == curVer) {
                clearCachedUpdateFiles()
            }
        } catch (_: Exception) {
        }
    }

    @JavascriptInterface
    fun clearDownloadedAPK() {
        clearCachedUpdateFiles()
    }

    private fun computeFileSha256(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        FileInputStream(file).use { input ->
            val buf = ByteArray(32 * 1024)
            while (true) {
                val n = input.read(buf)
                if (n <= 0) break
                digest.update(buf, 0, n)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }

    private fun hasVerifiedCachedApkFast(expectedSha256: String): Boolean {
        pruneInstalledUpdateCache()
        val apkFile = updateApkFile()
        if (!apkFile.exists() || apkFile.length() <= 0L) return false
        val exp = expectedSha256.trim().lowercase()
        // Never report a cached APK as ready without an explicit target SHA-256.
        if (exp.isEmpty() || !sha256Regex.matches(exp)) return false
        val shaFile = updateShaFile()
        if (!shaFile.exists()) return false
        return try {
            shaFile.readText(Charsets.UTF_8).trim().lowercase() == exp
        } catch (_: Exception) {
            false
        }
    }

    private fun launchApkInstaller(apkFile: File, expectedSha256: String) {
        activity.runOnUiThread {
            if (activity.isFinishing || activity.isDestroyed) return@runOnUiThread
            try {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O &&
                    !activity.packageManager.canRequestPackageInstalls()
                ) {
                    pendingInstallAfterPermission = true
                    pendingExpectedSha256 = expectedSha256
                    val permIntent = Intent(
                        Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:${activity.packageName}"),
                    )
                    activity.startActivity(permIntent)
                    emitProgress("need_permission", 98, "请开启「安装未知应用」权限，返回后将自动安装或点击「立即安装」")
                    return@runOnUiThread
                }
                pendingInstallAfterPermission = false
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
                emitProgress("ready_to_install", 100, "已调起系统安装器（如未弹出请点击「立即安装」）")
            } catch (e: Exception) {
                emitProgress("error", 0, "调起安装器失败: ${e.message ?: "未知错误"}")
            }
        }
    }

    fun onActivityResume() {
        pruneInstalledUpdateCache()
        if (!pendingInstallAfterPermission) return
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O ||
            activity.packageManager.canRequestPackageInstalls()
        ) {
            val sha = pendingExpectedSha256
            pendingInstallAfterPermission = false
            installDownloadedAPK(sha)
        } else {
            emitProgress("need_permission", 98, "尚未开启「安装未知应用」权限，请点击「立即安装」前往授权")
        }
    }

    @JavascriptInterface
    fun hasDownloadedAPK(expectedSha256: String): Boolean {
        return hasVerifiedCachedApkFast(expectedSha256)
    }

    @JavascriptInterface
    fun installDownloadedAPK(expectedSha256: String) {
        Thread({
            try {
                val apkFile = updateApkFile()
                if (!apkFile.exists() || apkFile.length() <= 0L) {
                    emitProgress("error", 0, "未找到已下载的安装包，请重新下载")
                    return@Thread
                }
                val exp = expectedSha256.trim().lowercase()
                if (exp.isNotEmpty()) {
                    if (!sha256Regex.matches(exp) || computeFileSha256(apkFile) != exp) {
                        apkFile.delete()
                        updateShaFile().delete()
                        emitProgress("error", 0, "本地安装包校验不一致，请重新下载")
                        return@Thread
                    }
                }
                launchApkInstaller(apkFile, exp)
            } catch (e: Exception) {
                emitProgress("error", 0, "调起安装器失败: ${e.message ?: "未知错误"}")
            }
        }, "plume-apk-installer").start()
    }

    @JavascriptInterface
    fun setUpdateTargetVersion(version: String) {
        lastTargetVersion = version.trim()
    }

    @JavascriptInterface
    fun downloadAndInstallAPK(url: String, expectedSha256: String) {
        downloadAndInstallAPKCandidates(JSONArray().put(url).toString(), expectedSha256)
    }

    @JavascriptInterface
    fun downloadAndInstallAPKCandidates(urlsJson: String, expectedSha256: String) {
        val urls = mutableListOf<String>()
        try {
            val arr = JSONArray(urlsJson)
            for (i in 0 until arr.length()) {
                val u = arr.optString(i).trim()
                if (u.startsWith("https://", ignoreCase = true)) {
                    urls.add(u)
                }
            }
        } catch (_: Exception) {
            emitProgress("error", 0, "更新包地址列表无效")
            return
        }
        val exp = expectedSha256.trim().lowercase()
        if (urls.isEmpty()) {
            emitProgress("error", 0, "更新包下载地址必须使用 HTTPS 协议")
            return
        }
        if (!sha256Regex.matches(exp)) {
            emitProgress("error", 0, "更新包缺少有效的 SHA-256 校验值，已取消安装")
            return
        }
        if (!updating.compareAndSet(false, true)) {
            emitProgress(lastUpdateStage, lastUpdatePercent, lastUpdateMessage)
            return
        }

        Thread({
            try {
                val apkFile = updateApkFile()
                val shaFile = updateShaFile()
                if (hasVerifiedCachedApkFast(exp) && computeFileSha256(apkFile) == exp) {
                    emitProgress("applying", 98, "检测到已下载安装包，正在调起安装...")
                    launchApkInstaller(apkFile, exp)
                    return@Thread
                }
                emitProgress("downloading", 0, "正在连接更新源...")
                var success = false
                var lastErr = "下载失败"

                for ((idx, cleanUrl) in urls.withIndex()) {
                    var conn: HttpURLConnection? = null
                    try {
                        emitProgress("downloading", 0, "正在连接更新源 (${idx + 1}/${urls.size})...")
                        if (apkFile.exists()) apkFile.delete()
                        conn = openHttpsConnection(cleanUrl)
                        val status = conn.responseCode
                        if (status != HttpURLConnection.HTTP_OK) {
                            lastErr = "下载失败: HTTP $status"
                            continue
                        }
                        val total = conn.contentLengthLong
                        val digest = MessageDigest.getInstance("SHA-256")
                        var downloaded = 0L
                        var lastPct = -1
                        var lastEmitTs = 0L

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
                                    val nowTs = System.currentTimeMillis()
                                    if (total > 0) {
                                        val pct = ((downloaded * 90) / total).toInt().coerceIn(0, 90)
                                        if (pct >= lastPct + 2 || nowTs - lastEmitTs >= 350L || pct == 90) {
                                            lastPct = pct
                                            lastEmitTs = nowTs
                                            emitProgress(
                                                "downloading",
                                                pct,
                                                "正在下载 APK (${formatMB(downloaded)} / ${formatMB(total)})...",
                                            )
                                        }
                                    } else if (nowTs - lastEmitTs >= 350L) {
                                        lastEmitTs = nowTs
                                        emitProgress("downloading", 0, "正在下载 APK (${formatMB(downloaded)})...")
                                    }
                                }
                            }
                        }

                        emitProgress("verifying", 94, "正在校验 SHA-256...")
                        val actualSha = digest.digest().joinToString("") { "%02x".format(it) }
                        if (actualSha != exp) {
                            apkFile.delete()
                            shaFile.delete()
                            lastErr = "SHA-256 校验失败，已取消安装"
                            continue
                        }
                        try {
                            shaFile.writeText(exp, Charsets.UTF_8)
                            updateMetaFile().writeText(
                                JSONObject().put("sha256", exp).put("version", lastTargetVersion).toString(),
                                Charsets.UTF_8,
                            )
                        } catch (_: Exception) {
                        }
                        success = true
                        break
                    } catch (e: Exception) {
                        lastErr = "下载失败: ${e.message ?: "未知错误"}"
                    } finally {
                        try {
                            conn?.disconnect()
                        } catch (_: Exception) {
                        }
                    }
                }

                if (!success) {
                    emitProgress("error", 0, lastErr)
                    return@Thread
                }

                emitProgress("applying", 98, "正在调起系统安装器...")
                launchApkInstaller(apkFile, exp)
            } catch (e: Exception) {
                emitProgress("error", 0, "更新失败: ${e.message ?: "未知错误"}")
            } finally {
                updating.set(false)
            }
        }, "plume-apk-updater").start()
    }

    private fun sanitizeFilename(raw: String): String {
        val base = raw.replace('\\', '/').substringAfterLast('/').trim()
        val cleaned = base.replace(Regex("[\\u0000-\\u001f\\u007f<>:\"/|?*]"), "_").trim('.', ' ')
        return if (cleaned.isEmpty()) "download.bin" else cleaned.take(180)
    }

    @JavascriptInterface
    fun startFileSave(id: String, filename: String): Boolean {
        if (!safeIdRegex.matches(id)) return false
        return try {
            cancelFileSave(id)
            val dir = File(activity.cacheDir, "downloads").apply { mkdirs() }
            val tempFile = File(dir, "$id.part")
            if (tempFile.exists()) tempFile.delete()
            val cleanName = sanitizeFilename(filename)
            val exec = Executors.newSingleThreadExecutor { runnable ->
                Thread(runnable, "plume-dl-$id").apply { isDaemon = true }
            }
            val sess = NativeDownloadSession(
                id = id,
                filename = cleanName,
                tempFile = tempFile,
                out = BufferedOutputStream(FileOutputStream(tempFile), NATIVE_DOWNLOAD_BUFFER_BYTES),
                digest = MessageDigest.getInstance("SHA-256"),
                executor = exec,
            )
            downloads[id] = sess
            true
        } catch (_: Exception) {
            false
        }
    }

    @JavascriptInterface
    fun writeFileChunk(id: String, base64Chunk: String): Boolean {
        val sess = downloads[id] ?: return false
        if (sess.cancelled.get() || sess.failed.get()) return false
        return try {
            val bytes = Base64.decode(base64Chunk, Base64.DEFAULT)
            if (sess.cancelled.get() || sess.failed.get()) return false
            sess.inFlight.acquire()
            if (sess.cancelled.get() || sess.failed.get()) {
                sess.inFlight.release()
                return false
            }
            sess.executor.execute {
                try {
                    if (!sess.cancelled.get() && !sess.failed.get()) {
                        sess.out.write(bytes)
                        sess.digest.update(bytes)
                        sess.written += bytes.size
                    }
                } catch (e: Exception) {
                    sess.failError.compareAndSet(null, e.message ?: "写入失败")
                    sess.failed.set(true)
                } finally {
                    sess.inFlight.release()
                }
            }
            true
        } catch (_: Exception) {
            cancelFileSave(id)
            false
        }
    }

    @JavascriptInterface
    fun finishFileSave(id: String, expectedSize: Long, expectedSha256: String): String {
        val sess = downloads.remove(id)
            ?: return JSONObject().put("ok", false).put("error", "下载会话不存在").toString()
        return try {
            sess.executor.shutdown()
            val drained = sess.executor.awaitTermination(60, TimeUnit.SECONDS)
            if (!drained) {
                sess.cancelled.set(true)
                sess.executor.shutdownNow()
                try { sess.out.close() } catch (_: Exception) {}
                try { sess.tempFile.delete() } catch (_: Exception) {}
                return JSONObject().put("ok", false).put("error", "写入磁盘超时").toString()
            }
            val written: Long
            val actualSha: String
            if (sess.cancelled.get()) {
                try { sess.out.close() } catch (_: Exception) {}
                try { sess.tempFile.delete() } catch (_: Exception) {}
                return JSONObject().put("ok", false).put("error", "已取消").toString()
            }
            if (sess.failed.get()) {
                try { sess.out.close() } catch (_: Exception) {}
                try { sess.tempFile.delete() } catch (_: Exception) {}
                return JSONObject().put("ok", false).put("error", sess.failError.get() ?: "写入失败").toString()
            }
            sess.out.flush()
            sess.out.close()
            written = sess.written
            actualSha = sess.digest.digest().joinToString("") { "%02x".format(it) }
            if (expectedSize > 0 && written != expectedSize) {
                sess.tempFile.delete()
                return JSONObject().put("ok", false).put("error", "下载文件大小校验失败").toString()
            }
            val expSha = expectedSha256.trim().lowercase()
            if (expSha.isNotEmpty() && actualSha != expSha) {
                sess.tempFile.delete()
                return JSONObject().put("ok", false).put("error", "下载文件 SHA-256 校验失败").toString()
            }

            val savedLabel = "Downloads/PlumeDesk/${sess.filename}"
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                val resolver = activity.contentResolver
                val values = ContentValues().apply {
                    put(MediaStore.Downloads.DISPLAY_NAME, sess.filename)
                    put(MediaStore.Downloads.MIME_TYPE, "application/octet-stream")
                    put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/PlumeDesk")
                    put(MediaStore.Downloads.IS_PENDING, 1)
                }
                val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                    ?: throw java.io.IOException("无法创建 MediaStore 下载条目")
                try {
                    resolver.openOutputStream(uri)?.use { dst ->
                        FileInputStream(sess.tempFile).use { src -> src.copyTo(dst, NATIVE_DOWNLOAD_BUFFER_BYTES) }
                    } ?: throw java.io.IOException("无法打开下载输出流")
                    val doneVals = ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }
                    resolver.update(uri, doneVals, null, null)
                } catch (e: Exception) {
                    resolver.delete(uri, null, null)
                    throw e
                }
            } else {
                val baseDir = activity.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS) ?: activity.filesDir
                val targetDir = File(baseDir, "PlumeDesk").apply { mkdirs() }
                var dest = File(targetDir, sess.filename)
                if (dest.exists()) {
                    val dot = sess.filename.lastIndexOf('.')
                    val stem = if (dot > 0) sess.filename.substring(0, dot) else sess.filename
                    val ext = if (dot > 0) sess.filename.substring(dot) else ""
                    dest = File(targetDir, "${stem}_${System.currentTimeMillis()}$ext")
                }
                FileInputStream(sess.tempFile).use { src ->
                    FileOutputStream(dest).use { dst -> src.copyTo(dst, NATIVE_DOWNLOAD_BUFFER_BYTES) }
                }
            }
            sess.tempFile.delete()
            JSONObject().put("ok", true).put("path", savedLabel).put("size", written).toString()
        } catch (e: Exception) {
            try { sess.out.close() } catch (_: Exception) {}
            try { sess.tempFile.delete() } catch (_: Exception) {}
            JSONObject().put("ok", false).put("error", e.message ?: "保存失败").toString()
        }
    }

    @JavascriptInterface
    fun cancelFileSave(id: String) {
        val sess = downloads.remove(id) ?: return
        sess.cancelled.set(true)
        sess.executor.shutdown()
        try {
            if (!sess.executor.awaitTermination(2, TimeUnit.SECONDS)) {
                sess.executor.shutdownNow()
            }
        } catch (_: InterruptedException) {
            sess.executor.shutdownNow()
            Thread.currentThread().interrupt()
        }
        try { sess.out.close() } catch (_: Exception) {}
        try { sess.tempFile.delete() } catch (_: Exception) {}
    }

    fun cleanup() {
        for (id in downloads.keys.toList()) {
            cancelFileSave(id)
        }
    }

    private fun formatMB(bytes: Long): String {
        val mb = bytes.toDouble() / (1024.0 * 1024.0)
        return String.format(java.util.Locale.US, "%.1fMB", mb)
    }

    private fun emitProgress(stage: String, percent: Int, message: String) {
        lastUpdateStage = stage
        lastUpdatePercent = percent
        lastUpdateMessage = message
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
