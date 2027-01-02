package io.plumebot.plumedesk

import android.annotation.SuppressLint
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.graphics.Color
import android.graphics.Rect
import android.net.Uri
import android.net.http.SslError
import android.os.Bundle
import android.view.ViewGroup
import android.view.ViewTreeObserver
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputConnection
import android.widget.FrameLayout
import android.webkit.PermissionRequest
import android.webkit.SslErrorHandler
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import java.util.concurrent.ConcurrentHashMap

private class PlumeWebView(context: Context) : WebView(context) {
    override fun onCreateInputConnection(outAttrs: EditorInfo): InputConnection? {
        val ic = super.onCreateInputConnection(outAttrs)
        outAttrs.imeOptions = outAttrs.imeOptions or
            EditorInfo.IME_FLAG_NO_EXTRACT_UI or
            EditorInfo.IME_FLAG_NO_FULLSCREEN
        return ic
    }
}

class MainActivity : AppCompatActivity() {
    private lateinit var rootContainer: FrameLayout
    private lateinit var webView: WebView
    private lateinit var assetServer: LocalAssetServer
    private lateinit var bridge: PlumeBridge
    private val trustedHosts = ConcurrentHashMap.newKeySet<String>()
    private var filePathCallback: ValueCallback<Array<Uri>>? = null
    private var lastImeCssPx = -1
    private var lastInsetLeft = 0
    private var lastInsetTop = 0
    private var lastInsetRight = 0
    private var lastInsetBottom = 0
    private var globalLayoutListener: ViewTreeObserver.OnGlobalLayoutListener? = null

    @Volatile
    private var isImmersive = false

    private val fileChooserLauncher = registerForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val cb = filePathCallback
        filePathCallback = null
        if (cb == null) return@registerForActivityResult
        if (result.resultCode != Activity.RESULT_OK || result.data == null) {
            cb.onReceiveValue(null)
            return@registerForActivityResult
        }
        val data = result.data!!
        val uris = mutableListOf<Uri>()
        val clip = data.clipData
        if (clip != null && clip.itemCount > 0) {
            for (i in 0 until clip.itemCount) {
                clip.getItemAt(i).uri?.let { uris.add(it) }
            }
        } else {
            data.data?.let { uris.add(it) }
        }
        cb.onReceiveValue(if (uris.isEmpty()) null else uris.toTypedArray())
    }

    fun setImmersiveState(enabled: Boolean) {
        isImmersive = enabled
        if (::rootContainer.isInitialized) {
            ViewCompat.requestApplyInsets(rootContainer)
        }
    }

    private fun applyBottomImePadding(imeBottomPx: Int, left: Int, top: Int, right: Int, navBottom: Int) {
        val effBottom = maxOf(imeBottomPx, navBottom)
        if (left != lastInsetLeft || top != lastInsetTop || right != lastInsetRight || effBottom != lastInsetBottom) {
            lastInsetLeft = left
            lastInsetTop = top
            lastInsetRight = right
            lastInsetBottom = effBottom
            rootContainer.setPadding(left, top, right, effBottom)
        }
        val imeCssPx = (imeBottomPx / resources.displayMetrics.density).toInt()
        if (imeCssPx != lastImeCssPx) {
            lastImeCssPx = imeCssPx
            webView.evaluateJavascript(
                "window.__plumeOnImeHeight && window.__plumeOnImeHeight($imeCssPx, true);",
                null,
            )
        }
    }

    private fun computeVisibleFrameImePx(): Int {
        val rect = Rect()
        window.decorView.getWindowVisibleDisplayFrame(rect)
        val totalHeight = window.decorView.rootView.height
        if (totalHeight <= 0 || rect.bottom <= 0) return 0
        val diff = totalHeight - rect.bottom
        val minImePx = (100 * resources.displayMetrics.density).toInt()
        return if (diff >= minImePx) diff else 0
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, false)

        assetServer = LocalAssetServer(assets)
        val port = assetServer.start()

        webView = PlumeWebView(this).apply {
            settings.javaScriptEnabled = true
            settings.domStorageEnabled = true
            settings.mediaPlaybackRequiresUserGesture = false
            settings.mixedContentMode = WebSettings.MIXED_CONTENT_ALWAYS_ALLOW
            settings.allowFileAccess = false
            settings.useWideViewPort = true
            settings.loadWithOverviewMode = true
            settings.cacheMode = WebSettings.LOAD_DEFAULT
        }

        rootContainer = FrameLayout(this).apply {
            setBackgroundColor(Color.BLACK)
            layoutParams = ViewGroup.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT,
            )
        }
        rootContainer.addView(
            webView,
            FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.MATCH_PARENT,
            ),
        )

        ViewCompat.setOnApplyWindowInsetsListener(rootContainer) { _, insets ->
            val imeInsetsPx = insets.getInsets(WindowInsetsCompat.Type.ime()).bottom
            val fallbackImePx = computeVisibleFrameImePx()
            val imeBottomPx = maxOf(imeInsetsPx, fallbackImePx)
            val barTypes = if (isImmersive) {
                0
            } else {
                WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout()
            }
            val bars = if (barTypes == 0) {
                androidx.core.graphics.Insets.NONE
            } else {
                insets.getInsets(barTypes)
            }
            applyBottomImePadding(imeBottomPx, bars.left, bars.top, bars.right, bars.bottom)
            WindowInsetsCompat.CONSUMED
        }

        // OEM landscape immersive fallback when IME WindowInsets are suppressed.
        val listener = ViewTreeObserver.OnGlobalLayoutListener {
            if (!::rootContainer.isInitialized || !::webView.isInitialized) return@OnGlobalLayoutListener
            val rootInsets = ViewCompat.getRootWindowInsets(rootContainer)
            val insetImePx = rootInsets?.getInsets(WindowInsetsCompat.Type.ime())?.bottom ?: 0
            val fallbackImePx = computeVisibleFrameImePx()
            val imeBottomPx = maxOf(insetImePx, fallbackImePx)
            val bars = if (isImmersive || rootInsets == null) {
                androidx.core.graphics.Insets.NONE
            } else {
                rootInsets.getInsets(
                    WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout(),
                )
            }
            applyBottomImePadding(imeBottomPx, bars.left, bars.top, bars.right, bars.bottom)
        }
        globalLayoutListener = listener
        window.decorView.viewTreeObserver.addOnGlobalLayoutListener(listener)

        bridge = PlumeBridge(this, webView, trustedHosts)
        webView.addJavascriptInterface(bridge, "PlumeAndroid")

        webView.webChromeClient = object : WebChromeClient() {
            override fun onPermissionRequest(request: PermissionRequest) {
                val origin = request.origin
                if (origin?.host == "127.0.0.1" && origin.port == port) {
                    request.grant(request.resources)
                } else {
                    request.deny()
                }
            }

            override fun onShowFileChooser(
                view: WebView?,
                callback: ValueCallback<Array<Uri>>?,
                params: FileChooserParams?,
            ): Boolean {
                filePathCallback?.onReceiveValue(null)
                filePathCallback = callback
                return try {
                    val intent = params?.createIntent() ?: Intent(Intent.ACTION_GET_CONTENT).apply {
                        addCategory(Intent.CATEGORY_OPENABLE)
                        type = "*/*"
                    }
                    intent.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true)
                    fileChooserLauncher.launch(intent)
                    true
                } catch (_: Exception) {
                    filePathCallback?.onReceiveValue(null)
                    filePathCallback = null
                    false
                }
            }
        }

        webView.webViewClient = object : WebViewClient() {
            override fun onReceivedSslError(
                view: WebView,
                handler: SslErrorHandler,
                error: SslError,
            ) {
                val host = try {
                    Uri.parse(error.url).host?.lowercase() ?: ""
                } catch (_: Exception) {
                    ""
                }
                if (host.isNotEmpty() && trustedHosts.contains(host)) {
                    handler.proceed()
                } else {
                    handler.cancel()
                }
            }

            override fun shouldOverrideUrlLoading(
                view: WebView,
                request: WebResourceRequest,
            ): Boolean {
                val url = request.url ?: return true
                if (url.scheme.equals("http", true) && url.host == "127.0.0.1" && url.port == port) {
                    return false
                }
                val scheme = url.scheme?.lowercase()
                if (scheme == "http" || scheme == "https") {
                    try {
                        startActivity(Intent(Intent.ACTION_VIEW, url))
                    } catch (_: Exception) {
                    }
                }
                return true
            }
        }

        setContentView(rootContainer)
        webView.loadUrl("http://127.0.0.1:$port/index.html")

        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                webView.evaluateJavascript(
                    "(function(){ return window.__plumeOnBackPressed ? Boolean(window.__plumeOnBackPressed()) : false; })()",
                ) { result ->
                    if (isFinishing || isDestroyed) return@evaluateJavascript
                    if (result != "true") {
                        if (webView.canGoBack()) {
                            webView.goBack()
                        } else {
                            moveTaskToBack(false)
                        }
                    }
                }
            }
        })
    }

    override fun onResume() {
        super.onResume()
        if (::bridge.isInitialized) {
            bridge.onActivityResume()
        }
        if (::webView.isInitialized) {
            webView.evaluateJavascript(
                "window.__plumeOnAppResume && window.__plumeOnAppResume();",
                null,
            )
        }
    }

    override fun onDestroy() {
        globalLayoutListener?.let {
            try {
                window.decorView.viewTreeObserver.removeOnGlobalLayoutListener(it)
            } catch (_: Exception) {
            }
        }
        globalLayoutListener = null
        filePathCallback?.onReceiveValue(null)
        filePathCallback = null
        if (::bridge.isInitialized) {
            bridge.cleanup()
        }
        assetServer.stop()
        if (::webView.isInitialized) {
            webView.removeJavascriptInterface("PlumeAndroid")
            (webView.parent as? ViewGroup)?.removeView(webView)
            webView.loadUrl("about:blank")
            webView.destroy()
        }
        super.onDestroy()
    }
}
