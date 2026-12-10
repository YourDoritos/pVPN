package com.pvpn.android

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject

/** A saved connection profile: a name plus an optional country filter.
 *  Empty country means "fastest (least loaded) free server overall". */
data class PvProfile(val name: String, val country: String)

/**
 * Non-secret user settings (nothing here is a credential — the session
 * lives in [SecureStore]). Persisted as one JSON blob.
 */
class SettingsStore(context: Context) {
    private val prefs = context.getSharedPreferences("pvpn_settings", Context.MODE_PRIVATE)

    var killSwitch: Boolean = true
    var autoReconnect: Boolean = true
    var customDns: String = ""
    var splitEnabled: Boolean = false
    var excludedApps: Set<String> = emptySet()
    var theme: String = "dracula"
    var username: String = ""
    var profiles: List<PvProfile> = emptyList()

    init {
        load()
    }

    private fun load() {
        val raw = prefs.getString(KEY, null) ?: return
        try {
            val o = JSONObject(raw)
            killSwitch = o.optBoolean("killSwitch", true)
            autoReconnect = o.optBoolean("autoReconnect", true)
            customDns = o.optString("customDns", "")
            splitEnabled = o.optBoolean("splitEnabled", false)
            theme = o.optString("theme", "dracula")
            username = o.optString("username", "")
            excludedApps = o.optJSONArray("excludedApps")?.let { arr ->
                buildSet { for (i in 0 until arr.length()) add(arr.optString(i)) }
            } ?: emptySet()
            profiles = o.optJSONArray("profiles")?.let { arr ->
                (0 until arr.length()).map {
                    val p = arr.optJSONObject(it)
                    PvProfile(p.optString("name"), p.optString("country"))
                }
            } ?: emptyList()
        } catch (e: Exception) {
            // Corrupt blob: fall back to defaults rather than crash.
        }
    }

    fun save() {
        val o = JSONObject()
        o.put("killSwitch", killSwitch)
        o.put("autoReconnect", autoReconnect)
        o.put("customDns", customDns)
        o.put("splitEnabled", splitEnabled)
        o.put("theme", theme)
        o.put("username", username)
        o.put("excludedApps", JSONArray(excludedApps.toList()))
        o.put("profiles", JSONArray().apply {
            profiles.forEach { p ->
                put(JSONObject().put("name", p.name).put("country", p.country))
            }
        })
        prefs.edit().putString(KEY, o.toString()).apply()
    }

    private companion object {
        const val KEY = "settings_json"
    }
}
