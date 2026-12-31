# Keep JavascriptInterface methods
-keepattributes *Annotation*
-keepclassmembers class io.plumebot.plumedesk.PlumeBridge {
    @android.webkit.JavascriptInterface <methods>;
}
