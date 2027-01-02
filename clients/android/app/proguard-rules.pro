# Keep JavascriptInterface class and methods
-keepattributes *Annotation*
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class io.plumebot.plumedesk.PlumeBridge {
    *;
}
-keep class io.plumebot.plumedesk.MainActivity {
    *;
}
