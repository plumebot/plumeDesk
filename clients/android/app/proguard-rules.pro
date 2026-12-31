# Keep JavascriptInterface class and methods
-keepattributes *Annotation*
-keep class io.plumebot.plumedesk.PlumeBridge {
    @android.webkit.JavascriptInterface <methods>;
}
