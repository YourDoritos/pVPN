# gomobile-generated JNI bridge classes are loaded/enumerated by name.
-keep class pvpnmobile.** { *; }
-keep class go.** { *; }
# WireGuard tunnel library uses JNI + reflection for its VpnService.
-keep class com.wireguard.android.backend.GoBackend** { *; }
-keep class com.wireguard.android.backend.GoBackend$VpnService { *; }
