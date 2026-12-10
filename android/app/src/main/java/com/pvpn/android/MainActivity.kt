package com.pvpn.android

import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.net.VpnService
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExposedDropdownMenuBox
import androidx.compose.material3.ExposedDropdownMenuDefaults
import androidx.compose.material3.MenuAnchorType
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject
import pvpnmobile.Pvpnmobile
import java.util.Locale

private data class Server(
    val name: String,
    val country: String,
    val city: String,
    val load: Int
)

private data class AppEntry(val label: String, val pkg: String)

private enum class Tab { HOME, PROFILES, SETTINGS }

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            PvpnApp()
        }
    }
}

// ---------------------------------------------------------------------------
// Error mapping: Go bridge errors look like
//   "auth request: API error 8002 (HTTP 422): The password is not correct..."
// Map known Proton codes/messages to friendly text; fall back to
// Proton's own message (already human-readable) in the red box.
// ---------------------------------------------------------------------------
private fun friendlyError(raw: String): Pair<String, String> {
    val m = Regex("""API error (\d+) \(HTTP (\d+)\): (.*)""").find(raw)
    val code = m?.groupValues?.getOrNull(1)
    val msg = m?.groupValues?.getOrNull(3) ?: raw
    val lower = msg.lowercase()
    return when {
        "username does not exist" in lower || "invalid username" in lower ->
            "Username not found" to "This username does not exist, please try again. Proton usernames may need the full address (name@proton.me)."
        "password is not correct" in lower || "incorrect password" in lower ->
            "Incorrect password" to "The password is not correct, please try again. Check Caps Lock — Proton rate-limits repeated failures."
        code == "5003" ->
            "App version too old" to "Proton no longer accepts this app version (client floor was raised). Update pVPN."
        code == "2028" || "too many" in lower ->
            "Too many attempts" to "Proton is rate-limiting login attempts. Wait a minute or two, then try again."
        code == "10013" ->
            "Session expired" to "Your Proton session has expired. Please log in again."
        code == "10002" ->
            "Account deleted" to "This Proton account no longer exists."
        code == "10003" ->
            "Account disabled" to "This Proton account has been disabled. Contact Proton support."
        "two-factor" in lower || "verification code" in lower || "2fa" in lower ->
            "Wrong 2FA code" to "That two-factor code was not accepted. Enter the current code from your authenticator app."
        "certificate" in lower && "plan" in lower ->
            "Not available on your plan" to "That server or feature needs a paid Proton plan. Free accounts can use Tier-0 servers."
        listOf("no such host", "dial", "timeout", "connection refused", "network is unreachable", "i/o timeout").any { it in lower } ->
            "No internet connection" to "Could not reach Proton. Check your connection and try again."
        else ->
            "Something went wrong" to msg
    }
}

private fun fmtDuration(ms: Long): String {
    val s = (ms.coerceAtLeast(0)) / 1000
    return "%d:%02d:%02d".format(s / 3600, (s % 3600) / 60, s % 60)
}

private fun fmtBytes(n: Long): String {
    if (n < 1024) return "$n B"
    var v = n.toDouble()
    var unit = "B"
    for (u in listOf("KB", "MB", "GB", "TB")) {
        v /= 1024
        unit = u
        if (v < 1024) break
    }
    return "%.1f %s".format(v, unit)
}

private fun flagEmoji(cc: String): String {
    val up = cc.uppercase()
    if (up.length != 2 || !up.all { it in 'A'..'Z' }) return "🌐"
    return up.map { String(Character.toChars(0x1F1E6 + (it - 'A'))) }.joinToString("")
}

private fun countryName(cc: String): String =
    Locale("", cc.uppercase()).getDisplayCountry(Locale.ENGLISH).ifBlank { cc.uppercase() }

private fun loadColor(load: Int) =
    when {
        load < 40 -> PvPalette.colors.success
        load < 70 -> PvPalette.colors.warning
        else -> PvPalette.colors.error
    }

@Composable
private fun PvpnApp() {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val secureStore = remember { SecureStore(context) }
    val settingsStore = remember { SettingsStore(context) }

    // --- settings (mirrored into Compose state, persisted on change) ---
    var themeName by remember { mutableStateOf(settingsStore.theme) }
    var killSwitch by remember { mutableStateOf(settingsStore.killSwitch) }
    var autoReconnect by remember { mutableStateOf(settingsStore.autoReconnect) }
    var customDns by remember { mutableStateOf(settingsStore.customDns) }
    var splitEnabled by remember { mutableStateOf(settingsStore.splitEnabled) }
    var excludedApps by remember { mutableStateOf(settingsStore.excludedApps) }
    var profiles by remember { mutableStateOf(settingsStore.profiles) }
    fun persistSettings() {
        settingsStore.theme = themeName
        settingsStore.killSwitch = killSwitch
        settingsStore.autoReconnect = autoReconnect
        settingsStore.customDns = customDns.trim()
        settingsStore.splitEnabled = splitEnabled
        settingsStore.excludedApps = excludedApps
        settingsStore.profiles = profiles
        settingsStore.save()
    }

    // --- Go bridge client (session rehydrated from Keystore store) ---
    val client = remember {
        val saved = secureStore.load()
        val created = try {
            Pvpnmobile.newClient(saved ?: "")
        } catch (e: Exception) {
            secureStore.clear()
            Pvpnmobile.newClient("")
        }
        GoBridge.client = created
        created
    }
    fun persistSession() = secureStore.save(client.sessionJSON())

    suspend fun bridge(block: () -> String): JSONObject =
        withContext(Dispatchers.IO) {
            val env = JSONObject(block())
            persistSession()
            env
        }

    // --- screen state ---
    var loggedIn by remember { mutableStateOf(client.isAuthenticated) }
    var needs2fa by remember { mutableStateOf(false) }
    var tab by remember { mutableStateOf(Tab.HOME) }
    var accountLabel by remember { mutableStateOf("") }
    var accountEmail by remember { mutableStateOf("") }
    var isFreePlan by remember { mutableStateOf(true) }
    var servers by remember { mutableStateOf<List<Server>>(emptyList()) }
    var busy by remember { mutableStateOf(false) }
    var status by remember { mutableStateOf("") }
    var loginError by remember { mutableStateOf<Pair<String, String>?>(null) }
    var expanded by remember { mutableStateOf<Set<String>>(emptySet()) }
    var showLogoutConfirm by remember { mutableStateOf(false) }
    var locationIp by remember { mutableStateOf("") }
    var locationCountry by remember { mutableStateOf("") }
    var locationIsp by remember { mutableStateOf("") }
    var apps by remember { mutableStateOf<List<AppEntry>>(emptyList()) }

    val connectedServer = TunnelState.connectedServer
    val connecting = TunnelState.connecting
    var nowMs by remember { mutableStateOf(System.currentTimeMillis()) }
    LaunchedEffect(Unit) {
        while (true) {
            delay(1000)
            nowMs = System.currentTimeMillis()
        }
    }

    fun loadLocation() {
        scope.launch {
            try {
                val loc = bridge { client.location() }
                if (loc.optBoolean("ok")) {
                    locationIp = loc.optString("ip")
                    locationCountry = loc.optString("country")
                    locationIsp = loc.optString("isp")
                }
            } catch (e: Exception) { /* header just keeps last values */ }
        }
    }

    fun loadAccountAndServers() {
        scope.launch {
            busy = true
            try {
                val acc = bridge { client.accountInfo() }
                if (acc.optBoolean("ok")) {
                    isFreePlan = acc.optBoolean("is_free", true)
                    accountLabel = if (isFreePlan) "Proton Free (Tier 0 servers only)"
                    else acc.optString("plan_title")
                }
                val sess = JSONObject(client.sessionJSON())
                accountEmail = sess.optString("login_email")

                val res = bridge { client.servers() }
                if (!res.optBoolean("ok")) {
                    status = friendlyError(res.optString("error")).second
                    return@launch
                }
                val arr = res.optJSONArray("servers") ?: return@launch
                val list = mutableListOf<Server>()
                for (i in 0 until arr.length()) {
                    val s = arr.getJSONObject(i)
                    list.add(Server(s.optString("name"), s.optString("country"), s.optString("city"), s.optInt("load")))
                }
                servers = list
                status = if (list.isEmpty()) "No free servers right now — pull Refresh in a bit."
                else "${list.size} free servers"
                loadLocation()
            } catch (e: Exception) {
                status = friendlyError(e.message ?: "network error").second
            } finally {
                busy = false
            }
        }
    }

    fun doConnect(serverName: String) {
        scope.launch {
            busy = true
            status = "Connecting to $serverName…"
            try {
                val res = bridge { client.connectConfig(serverName) }
                if (!res.optBoolean("ok")) {
                    status = friendlyError(res.optString("error")).second
                    return@launch
                }
                val intent = Intent(context, PvService::class.java).apply {
                    putExtra(PvService.EXTRA_PRIVATE_KEY, res.optString("private_key"))
                    putExtra(PvService.EXTRA_PUBLIC_KEY, res.optString("public_key"))
                    putExtra(PvService.EXTRA_ENDPOINT, res.optString("endpoint"))
                    putExtra(PvService.EXTRA_SERVER, serverName)
                    putExtra(PvService.EXTRA_ADDRESS, res.optString("address", "10.2.0.2/32"))
                    putExtra(
                        PvService.EXTRA_DNS,
                        customDns.trim().ifBlank { res.optString("dns", "10.2.0.1") }
                    )
                    putExtra(PvService.EXTRA_MTU, res.optInt("mtu", 1420))
                    putExtra(PvService.EXTRA_KILL_SWITCH, killSwitch)
                    putExtra(PvService.EXTRA_AUTO_RECONNECT, autoReconnect)
                    if (splitEnabled) {
                        putExtra(PvService.EXTRA_EXCLUDED_APPS, excludedApps.toTypedArray())
                    }
                }
                context.startService(intent)
                status = "Connecting to $serverName…"
            } catch (e: Exception) {
                status = friendlyError(e.message ?: "connect failed").second
            } finally {
                busy = false
            }
        }
    }

    var pendingConnect by remember { mutableStateOf<String?>(null) }
    val vpnPermissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult()
    ) { result ->
        val target = pendingConnect
        pendingConnect = null
        if (result.resultCode == Activity.RESULT_OK && target != null) {
            doConnect(target)
        } else {
            status = "VPN permission denied — tap Connect again and allow it."
        }
    }

    fun connect(serverName: String) {
        val intent = VpnService.prepare(context)
        if (intent != null) {
            pendingConnect = serverName
            vpnPermissionLauncher.launch(intent)
        } else {
            doConnect(serverName)
        }
    }

    fun fastestServer(country: String = ""): Server? {
        val pool = if (country.isBlank()) servers else servers.filter { it.country.equals(country, true) }
        return pool.minWithOrNull(compareBy<Server> { it.load }.thenBy { it.name })
    }

    fun connectFastest(country: String = "") {
        val s = fastestServer(country)
        if (s == null) {
            status = "No free servers available right now."
            return
        }
        connect(s.name)
    }

    fun disconnect() {
        context.startService(Intent(context, PvService::class.java).setAction(PvService.ACTION_STOP))
        TunnelState.connectedServer = null
        status = "Disconnected"
        loadLocation()
    }

    fun logout() {
        scope.launch {
            busy = true
            try {
                context.startService(
                    Intent(context, PvService::class.java).setAction(PvService.ACTION_STOP)
                )
                withContext(Dispatchers.IO) { client.logout() }
                secureStore.clear()
                TunnelState.connectedServer = null
                loggedIn = false
                needs2fa = false
                tab = Tab.HOME
                servers = emptyList()
                accountLabel = ""
                accountEmail = ""
                status = ""
            } catch (e: Exception) {
                status = friendlyError(e.message ?: "logout failed").second
            } finally {
                busy = false
            }
        }
    }

    LaunchedEffect(loggedIn) {
        if (loggedIn) {
            loadAccountAndServers()
        }
    }
    LaunchedEffect(tab, connectedServer) {
        if (loggedIn && tab == Tab.HOME) loadLocation()
        // Handshake landed: the transient "Connecting to X…" status is stale.
        if (connectedServer != null) status = ""
    }
    LaunchedEffect(tab, splitEnabled) {
        if (splitEnabled && apps.isEmpty()) {
            apps = withContext(Dispatchers.IO) {
                val pm = context.packageManager
                pm.getInstalledApplications(PackageManager.GET_META_DATA)
                    .filter { pm.getLaunchIntentForPackage(it.packageName) != null }
                    .map { AppEntry(it.loadLabel(pm).toString(), it.packageName) }
                    .sortedBy { it.label.lowercase() }
            }
        }
    }

    PvTheme(themeName) {
        val colors = PvPalette.colors
        Surface(modifier = Modifier.fillMaxSize(), color = colors.background) {
            if (!loggedIn) {
                LoginScreen(
                    initialUsername = settingsStore.username,
                    needs2fa = needs2fa,
                    busy = busy,
                    error = loginError,
                    onLogin = { user, pass ->
                        scope.launch {
                            busy = true
                            loginError = null
                            try {
                                val res = bridge { client.login(user, pass) }
                                if (!res.optBoolean("ok")) {
                                    loginError = friendlyError(res.optString("error"))
                                    return@launch
                                }
                                settingsStore.username = user
                                settingsStore.save()
                                needs2fa = res.optBoolean("needs2fa")
                                if (!needs2fa) {
                                    loggedIn = true
                                    loadAccountAndServers()
                                }
                            } catch (e: Exception) {
                                loginError = friendlyError(e.message ?: "login failed")
                            } finally {
                                busy = false
                            }
                        }
                    },
                    onSubmit2fa = { code ->
                        scope.launch {
                            busy = true
                            loginError = null
                            try {
                                val res = bridge { client.submit2FA(code) }
                                if (res.optBoolean("ok")) {
                                    needs2fa = false
                                    loggedIn = true
                                    loadAccountAndServers()
                                } else {
                                    loginError = friendlyError(res.optString("error"))
                                }
                            } catch (e: Exception) {
                                loginError = friendlyError(e.message ?: "2FA failed")
                            } finally {
                                busy = false
                            }
                        }
                    }
                )
            } else {
                Column(modifier = Modifier.fillMaxSize()) {
                    Box(modifier = Modifier.weight(1f).fillMaxWidth()) {
                        when (tab) {
                            Tab.HOME -> HomeTab(
                                colors = colors,
                                connectedServer = connectedServer,
                                connecting = connecting,
                                servers = servers,
                                busy = busy,
                                status = TunnelState.error ?: status,
                                locationIp = locationIp,
                                locationCountry = locationCountry,
                                expanded = expanded,
                                onToggleCountry = { cc ->
                                    expanded = if (cc in expanded) expanded - cc else expanded + cc
                                },
                                onConnectFastest = { connectFastest() },
                                onConnectCountry = { connectFastest(it) },
                                onConnectServer = { connect(it) },
                                onDisconnect = { disconnect() },
                                onRefresh = { loadAccountAndServers() },
                                nowMs = nowMs
                            )
                            Tab.PROFILES -> ProfilesTab(
                                colors = colors,
                                servers = servers,
                                profiles = profiles,
                                onConnectFastest = { connectFastest() },
                                onConnectProfile = { p -> connectFastest(p.country) },
                                onCreateProfile = { p ->
                                    profiles = profiles + p
                                    persistSettings()
                                },
                                onDeleteProfile = { p ->
                                    profiles = profiles - p
                                    persistSettings()
                                }
                            )
                            Tab.SETTINGS -> SettingsTab(
                                colors = colors,
                                accountEmail = accountEmail,
                                accountLabel = accountLabel,
                                isFreePlan = isFreePlan,
                                themeName = themeName,
                                onThemeChange = { themeName = it; persistSettings() },
                                killSwitch = killSwitch,
                                onKillSwitch = { killSwitch = it; persistSettings() },
                                autoReconnect = autoReconnect,
                                onAutoReconnect = { autoReconnect = it; persistSettings() },
                                customDns = customDns,
                                onCustomDns = { customDns = it; persistSettings() },
                                splitEnabled = splitEnabled,
                                onSplitEnabled = { splitEnabled = it; persistSettings() },
                                excludedApps = excludedApps,
                                onToggleApp = { pkg ->
                                    excludedApps = if (pkg in excludedApps) excludedApps - pkg else excludedApps + pkg
                                    persistSettings()
                                },
                                apps = apps,
                                onLogoutRequest = { showLogoutConfirm = true }
                            )
                        }
                    }
                    BottomCapsule(tab) { tab = it }
                }

                if (showLogoutConfirm) {
                    AlertDialog(
                        onDismissRequest = { showLogoutConfirm = false },
                        title = { Text("Log out?") },
                        text = { Text("You will be disconnected from Proton. Your settings and profiles stay on this device.") },
                        confirmButton = {
                            TextButton(onClick = {
                                showLogoutConfirm = false
                                logout()
                            }) { Text("Log out", color = colors.error) }
                        },
                        dismissButton = {
                            TextButton(onClick = { showLogoutConfirm = false }) { Text("Cancel") }
                        }
                    )
                }
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Login
// ---------------------------------------------------------------------------

@Composable
private fun ErrorBox(title: String, body: String) {
    val colors = PvPalette.colors
    Surface(
        shape = RoundedCornerShape(12.dp),
        color = colors.error.copy(alpha = 0.16f),
        modifier = Modifier.fillMaxWidth()
    ) {
        Row(modifier = Modifier.padding(12.dp)) {
            Text("⚠", color = colors.error, fontSize = 20.sp)
            Spacer(Modifier.size(10.dp))
            Column {
                Text(title, color = colors.error, fontWeight = FontWeight.Bold)
                Text(body, color = colors.onBackground, fontSize = 13.sp)
            }
        }
    }
}

@Composable
private fun LoginScreen(
    initialUsername: String,
    needs2fa: Boolean,
    busy: Boolean,
    error: Pair<String, String>?,
    onLogin: (String, String) -> Unit,
    onSubmit2fa: (String) -> Unit
) {
    val colors = PvPalette.colors
    var username by remember { mutableStateOf(initialUsername) }
    var password by remember { mutableStateOf("") }
    var code by remember { mutableStateOf("") }
    var showPassword by remember { mutableStateOf(false) }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(24.dp)
    ) {
        Spacer(Modifier.size(48.dp))
        Text("pVPN", fontSize = 44.sp, fontWeight = FontWeight.Bold, color = colors.primary)
        Text(
            "Proton VPN · light client",
            color = colors.subtext,
            style = MaterialTheme.typography.bodyMedium
        )
        Spacer(Modifier.size(32.dp))

        if (error != null) {
            ErrorBox(error.first, error.second)
            Spacer(Modifier.size(16.dp))
        }

        if (needs2fa) {
            Text("Two-factor authentication", style = MaterialTheme.typography.titleMedium)
            Spacer(Modifier.size(4.dp))
            Text("Enter the 6-digit code from your authenticator app.", color = colors.subtext)
            Spacer(Modifier.size(12.dp))
            OutlinedTextField(
                value = code,
                onValueChange = { code = it },
                label = { Text("TOTP code") },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
                keyboardOptions = KeyboardOptions(keyboardType = androidx.compose.ui.text.input.KeyboardType.NumberPassword),
                keyboardActions = KeyboardActions(onDone = {
                    if (code.isNotBlank() && !busy) onSubmit2fa(code.trim())
                })
            )
            Spacer(Modifier.size(16.dp))
            Button(
                onClick = { onSubmit2fa(code.trim()) },
                enabled = !busy && code.isNotBlank(),
                modifier = Modifier.fillMaxWidth().height(52.dp),
                shape = RoundedCornerShape(14.dp)
            ) {
                if (busy) CircularProgressIndicator(modifier = Modifier.size(20.dp))
                else Text("Verify", fontWeight = FontWeight.Bold)
            }
        } else {
            OutlinedTextField(
                value = username,
                onValueChange = { username = it },
                label = { Text("Email / username") },
                singleLine = true,
                modifier = Modifier.fillMaxWidth(),
                keyboardOptions = KeyboardOptions(
                    keyboardType = androidx.compose.ui.text.input.KeyboardType.Ascii,
                    imeAction = ImeAction.Next
                )
            )
            Spacer(Modifier.size(12.dp))
            OutlinedTextField(
                value = password,
                onValueChange = { password = it },
                label = { Text("Password") },
                singleLine = true,
                visualTransformation = if (showPassword) VisualTransformation.None else PasswordVisualTransformation(),
                trailingIcon = {
                    TextButton(onClick = { showPassword = !showPassword }) {
                        Text(if (showPassword) "Hide" else "Show", color = colors.primary)
                    }
                },
                modifier = Modifier.fillMaxWidth(),
                keyboardOptions = KeyboardOptions(
                    keyboardType = androidx.compose.ui.text.input.KeyboardType.Password,
                    imeAction = ImeAction.Done
                ),
                keyboardActions = KeyboardActions(onDone = {
                    if (username.isNotBlank() && password.isNotBlank() && !busy) {
                        onLogin(username.trim(), password)
                    }
                })
            )
            Spacer(Modifier.size(20.dp))
            Button(
                onClick = { onLogin(username.trim(), password) },
                enabled = !busy && username.isNotBlank() && password.isNotBlank(),
                modifier = Modifier.fillMaxWidth().height(52.dp),
                shape = RoundedCornerShape(14.dp)
            ) {
                if (busy) CircularProgressIndicator(modifier = Modifier.size(20.dp))
                else Text("Log in", fontWeight = FontWeight.Bold, fontSize = 16.sp)
            }
        }

        Spacer(Modifier.size(16.dp))
        Text(
            "Free accounts supported — Tier-0 servers only. No tracking, no ads.",
            color = colors.subtext,
            fontSize = 12.sp
        )
    }
}

// ---------------------------------------------------------------------------
// Home tab
// ---------------------------------------------------------------------------

@Composable
private fun LoadCapsule(load: Int) {
    val colors = PvPalette.colors
    Surface(shape = RoundedCornerShape(50), color = colors.surfaceVariant) {
        Text(
            "$load%",
            color = loadColor(load),
            fontSize = 12.sp,
            fontWeight = FontWeight.Bold,
            modifier = Modifier.padding(horizontal = 10.dp, vertical = 3.dp)
        )
    }
}

@Composable
private fun HomeTab(
    colors: PvColors,
    connectedServer: String?,
    connecting: Boolean,
    servers: List<Server>,
    busy: Boolean,
    status: String,
    locationIp: String,
    locationCountry: String,
    expanded: Set<String>,
    onToggleCountry: (String) -> Unit,
    onConnectFastest: () -> Unit,
    onConnectCountry: (String) -> Unit,
    onConnectServer: (String) -> Unit,
    onDisconnect: () -> Unit,
    onRefresh: () -> Unit,
    nowMs: Long
) {
    val connected = connectedServer != null
    val byCountry = servers.groupBy { it.country }
    val countryOrder = byCountry.entries
        .sortedBy { it.value.minOf { s -> s.load } }
        .map { it.key }

    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)
    ) {
        // --- protection header ---
        item {
            Surface(shape = RoundedCornerShape(20.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(20.dp),
                    horizontalAlignment = Alignment.CenterHorizontally
                ) {
                    if (connecting) {
                        Text("CONNECTING…", color = colors.warning, fontWeight = FontWeight.Bold, fontSize = 13.sp)
                    } else if (connected) {
                        Text("✓ PROTECTED", color = colors.success, fontWeight = FontWeight.Bold, fontSize = 13.sp)
                    } else {
                        Text("⚠ NOT PROTECTED", color = colors.warning, fontWeight = FontWeight.Bold, fontSize = 13.sp)
                    }
                    Spacer(Modifier.size(6.dp))
                    Text(
                        locationIp.ifBlank { "—" },
                        fontSize = 30.sp,
                        fontWeight = FontWeight.Bold,
                        color = colors.onBackground
                    )
                    if (connected) {
                        val srv = servers.firstOrNull { it.name == connectedServer }
                        Text(
                            "$connectedServer${srv?.let { " · ${it.city}, ${countryName(it.country)}" } ?: ""}",
                            fontSize = 18.sp,
                            fontWeight = FontWeight.Bold,
                            color = colors.primary
                        )
                        Text(
                            "${fmtDuration(nowMs - TunnelState.connectedAtMs)} · ↓ ${fmtBytes(TunnelState.rxBytes)} · ↑ ${fmtBytes(TunnelState.txBytes)}",
                            color = colors.subtext,
                            fontSize = 13.sp
                        )
                    } else {
                        val where = listOf(locationCountry, "Your real IP is visible to websites.")
                        Text(if (locationCountry.isNotBlank()) "via ${countryName(locationCountry)}" else where[1],
                            color = colors.subtext, fontSize = 13.sp)
                    }
                }
            }
        }

        // --- big connect button ---
        item {
            Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.fillMaxWidth()) {
                Box(
                    modifier = Modifier
                        .size(132.dp)
                        .clip(CircleShape)
                        .background(if (connected) colors.error else colors.primary)
                        .clickable(enabled = !connecting && !busy) {
                            if (connected) onDisconnect() else onConnectFastest()
                        },
                    contentAlignment = Alignment.Center
                ) {
                    if (connecting) {
                        CircularProgressIndicator(color = colors.onPrimary, modifier = Modifier.size(40.dp))
                    } else {
                        Text(
                            if (connected) "Disconnect" else "Connect",
                            color = if (connected) colors.onError else colors.onPrimary,
                            fontWeight = FontWeight.Bold,
                            fontSize = 18.sp
                        )
                    }
                }
                Text(
                    if (connected) "Tap to disconnect" else "Fastest free server (least loaded)",
                    color = colors.subtext,
                    fontSize = 12.sp,
                    modifier = Modifier.padding(top = 6.dp)
                )
            }
        }

        if (status.isNotBlank()) {
            item {
                Text(status, color = colors.subtext, fontSize = 13.sp)
            }
        }

        // --- country folders ---
        item {
            Row(modifier = Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                Text("Free servers by country", style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
                TextButton(onClick = onRefresh, enabled = !busy) { Text("Refresh") }
            }
        }
        items(countryOrder) { cc ->
            val list = byCountry[cc]!!.sortedBy { it.load }
            val minLoad = list.first().load
            val isOpen = cc in expanded
            Column {
                Surface(
                    shape = RoundedCornerShape(16.dp),
                    color = colors.surface,
                    modifier = Modifier.fillMaxWidth().clickable { onToggleCountry(cc) }
                ) {
                    Row(
                        modifier = Modifier.padding(14.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Text(flagEmoji(cc), fontSize = 22.sp)
                        Spacer(Modifier.size(10.dp))
                        Column(modifier = Modifier.weight(1f)) {
                            Text(countryName(cc), fontWeight = FontWeight.Bold, color = colors.onSurface)
                            Text("${list.size} servers", color = colors.subtext, fontSize = 12.sp)
                        }
                        LoadCapsule(minLoad)
                        Spacer(Modifier.size(6.dp))
                        TextButton(onClick = { onConnectCountry(cc) }, enabled = !connecting) {
                            Text("⚡ Connect", color = colors.primary, fontWeight = FontWeight.Bold)
                        }
                        Text(if (isOpen) "▾" else "▸", color = colors.subtext, fontSize = 18.sp)
                    }
                }
                if (isOpen) {
                    list.forEach { s ->
                        Surface(
                            shape = RoundedCornerShape(12.dp),
                            color = colors.background,
                            modifier = Modifier.fillMaxWidth().padding(start = 12.dp, top = 6.dp)
                                .clickable(enabled = !connecting) { onConnectServer(s.name) }
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                                verticalAlignment = Alignment.CenterVertically
                            ) {
                                Column(modifier = Modifier.weight(1f)) {
                                    Text(s.name, fontWeight = FontWeight.SemiBold, color = colors.onBackground)
                                    Text(s.city, color = colors.subtext, fontSize = 12.sp)
                                }
                                if (s.name == connectedServer) {
                                    Text("● Connected", color = colors.success, fontSize = 12.sp, fontWeight = FontWeight.Bold)
                                    Spacer(Modifier.size(8.dp))
                                }
                                Column(horizontalAlignment = Alignment.End) {
                                    Text("${s.load}%", color = loadColor(s.load), fontSize = 12.sp, fontWeight = FontWeight.Bold)
                                    LinearProgressIndicator(
                                        progress = { (s.load.coerceIn(0, 100)) / 100f },
                                        color = loadColor(s.load),
                                        modifier = Modifier.size(width = 64.dp, height = 4.dp)
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
        item { Spacer(Modifier.size(8.dp)) }
    }
}

// ---------------------------------------------------------------------------
// Profiles tab
// ---------------------------------------------------------------------------

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ProfilesTab(
    colors: PvColors,
    servers: List<Server>,
    profiles: List<PvProfile>,
    onConnectFastest: () -> Unit,
    onConnectProfile: (PvProfile) -> Unit,
    onCreateProfile: (PvProfile) -> Unit,
    onDeleteProfile: (PvProfile) -> Unit
) {
    var name by remember { mutableStateOf("") }
    var country by remember { mutableStateOf("") }
    var menuOpen by remember { mutableStateOf(false) }
    val countries = servers.map { it.country }.distinct().sorted()

    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)
    ) {
        item {
            Text("Profiles", style = MaterialTheme.typography.headlineSmall, color = colors.onBackground)
            Text("One tap connects you to the least-loaded free server.", color = colors.subtext, fontSize = 13.sp)
        }
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Row(modifier = Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text("Fastest server", fontWeight = FontWeight.Bold, color = colors.onSurface)
                        Text("Any country · least loaded right now", color = colors.subtext, fontSize = 12.sp)
                    }
                    Button(onClick = onConnectFastest, shape = RoundedCornerShape(50)) { Text("Connect") }
                }
            }
        }
        items(profiles) { p ->
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Row(modifier = Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text(p.name, fontWeight = FontWeight.Bold, color = colors.onSurface)
                        Text(
                            if (p.country.isBlank()) "Any country · least loaded"
                            else "${flagEmoji(p.country)} ${countryName(p.country)} · least loaded there",
                            color = colors.subtext, fontSize = 12.sp
                        )
                    }
                    TextButton(onClick = { onConnectProfile(p) }) { Text("Connect", fontWeight = FontWeight.Bold) }
                    TextButton(onClick = { onDeleteProfile(p) }) { Text("✕", color = colors.error) }
                }
            }
        }
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Text("New profile", fontWeight = FontWeight.Bold, color = colors.onSurface)
                    Spacer(Modifier.size(10.dp))
                    OutlinedTextField(
                        value = name,
                        onValueChange = { name = it },
                        label = { Text("Profile name") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                    Spacer(Modifier.size(10.dp))
                    ExposedDropdownMenuBox(expanded = menuOpen, onExpandedChange = { menuOpen = it }) {
                        OutlinedTextField(
                            value = if (country.isBlank()) "Fastest (any country)" else "${flagEmoji(country)} ${countryName(country)}",
                            onValueChange = {},
                            readOnly = true,
                            label = { Text("Country") },
                            trailingIcon = { ExposedDropdownMenuDefaults.TrailingIcon(expanded = menuOpen) },
                            modifier = Modifier.fillMaxWidth().menuAnchor(MenuAnchorType.PrimaryNotEditable, true)
                        )
                        ExposedDropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                            DropdownMenuItem(
                                text = { Text("Fastest (any country)") },
                                onClick = { country = ""; menuOpen = false }
                            )
                            countries.forEach { cc ->
                                DropdownMenuItem(
                                    text = { Text("${flagEmoji(cc)} ${countryName(cc)}") },
                                    onClick = { country = cc; menuOpen = false }
                                )
                            }
                        }
                    }
                    Spacer(Modifier.size(12.dp))
                    Button(
                        onClick = {
                            onCreateProfile(PvProfile(name.trim(), country))
                            name = ""
                            country = ""
                        },
                        enabled = name.isNotBlank(),
                        modifier = Modifier.fillMaxWidth().height(48.dp),
                        shape = RoundedCornerShape(12.dp)
                    ) { Text("Save profile", fontWeight = FontWeight.Bold) }
                }
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Settings tab
// ---------------------------------------------------------------------------

@Composable
private fun SettingSwitchRow(
    title: String,
    desc: String,
    checked: Boolean,
    enabled: Boolean = true,
    onChange: (Boolean) -> Unit
) {
    val colors = PvPalette.colors
    Row(modifier = Modifier.fillMaxWidth().padding(vertical = 6.dp), verticalAlignment = Alignment.CenterVertically) {
        Column(modifier = Modifier.weight(1f)) {
            Text(title, color = if (enabled) colors.onSurface else colors.subtext, fontWeight = FontWeight.SemiBold)
            Text(desc, color = colors.subtext, fontSize = 12.sp)
        }
        Switch(checked = checked, onCheckedChange = onChange, enabled = enabled)
    }
}

@Composable
private fun SettingsTab(
    colors: PvColors,
    accountEmail: String,
    accountLabel: String,
    isFreePlan: Boolean,
    themeName: String,
    onThemeChange: (String) -> Unit,
    killSwitch: Boolean,
    onKillSwitch: (Boolean) -> Unit,
    autoReconnect: Boolean,
    onAutoReconnect: (Boolean) -> Unit,
    customDns: String,
    onCustomDns: (String) -> Unit,
    splitEnabled: Boolean,
    onSplitEnabled: (Boolean) -> Unit,
    excludedApps: Set<String>,
    onToggleApp: (String) -> Unit,
    apps: List<AppEntry>,
    onLogoutRequest: () -> Unit
) {
    LazyColumn(
        modifier = Modifier.fillMaxSize().padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp)
    ) {
        item {
            Text("Settings", style = MaterialTheme.typography.headlineSmall, color = colors.onBackground)
        }

        // Account
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Text("Account", fontWeight = FontWeight.Bold, color = colors.onSurface)
                    Spacer(Modifier.size(4.dp))
                    Text(accountEmail.ifBlank { "—" }, color = colors.onSurface)
                    Text(accountLabel, color = colors.subtext, fontSize = 13.sp)
                    if (isFreePlan) {
                        Text("Free plan: Tier-0 servers, 1 device. Paid features below stay locked.",
                            color = colors.subtext, fontSize = 12.sp)
                    }
                    Spacer(Modifier.size(12.dp))
                    OutlinedButton(
                        onClick = onLogoutRequest,
                        modifier = Modifier.fillMaxWidth().height(46.dp),
                        shape = RoundedCornerShape(12.dp),
                        colors = ButtonDefaults.outlinedButtonColors(contentColor = colors.error)
                    ) { Text("Log out", fontWeight = FontWeight.Bold) }
                }
            }
        }

        // Appearance
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Text("Appearance", fontWeight = FontWeight.Bold, color = colors.onSurface)
                    Text("Theme applies instantly and is remembered.", color = colors.subtext, fontSize = 12.sp)
                    Spacer(Modifier.size(10.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        ThemePresets.forEach { (key, preset) ->
                            val selected = themeName == key
                            Surface(
                                shape = RoundedCornerShape(50),
                                color = if (selected) colors.primary else colors.surfaceVariant,
                                modifier = Modifier.clickable { onThemeChange(key) }
                            ) {
                                Row(
                                    modifier = Modifier.padding(horizontal = 14.dp, vertical = 7.dp),
                                    verticalAlignment = Alignment.CenterVertically
                                ) {
                                    Box(
                                        Modifier.size(12.dp).clip(CircleShape)
                                            .background(preset.second.background)
                                    )
                                    Spacer(Modifier.size(6.dp))
                                    Text(
                                        preset.first,
                                        color = if (selected) colors.onPrimary else colors.onSurface,
                                        fontWeight = FontWeight.SemiBold, fontSize = 13.sp
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }

        // Connection
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Text("Connection", fontWeight = FontWeight.Bold, color = colors.onSurface)
                    SettingSwitchRow(
                        "Kill switch",
                        "Block all traffic if the tunnel drops (no leaks).",
                        killSwitch, onChange = onKillSwitch
                    )
                    SettingSwitchRow(
                        "Auto-reconnect",
                        "Bring the tunnel back after the system restarts the service.",
                        autoReconnect, onChange = onAutoReconnect
                    )
                    Spacer(Modifier.size(8.dp))
                    OutlinedTextField(
                        value = customDns,
                        onValueChange = onCustomDns,
                        label = { Text("Custom DNS (blank = Proton 10.2.0.1)") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                        keyboardOptions = KeyboardOptions(keyboardType = androidx.compose.ui.text.input.KeyboardType.Ascii)
                    )
                    Row(modifier = Modifier.fillMaxWidth().padding(top = 10.dp), verticalAlignment = Alignment.CenterVertically) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text("Protocol", color = colors.subtext, fontWeight = FontWeight.SemiBold)
                            Text("WireGuard/UDP now · Stealth (TLS) coming later", color = colors.subtext, fontSize = 12.sp)
                        }
                        Text("WireGuard", color = colors.onSurface, fontWeight = FontWeight.SemiBold)
                    }
                }
            }
        }

        // Paid features (locked on free)
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Text("Features", fontWeight = FontWeight.Bold, color = colors.onSurface, modifier = Modifier.weight(1f))
                        if (isFreePlan) {
                            Surface(shape = RoundedCornerShape(50), color = colors.surfaceVariant) {
                                Text("PAID", color = colors.warning, fontSize = 11.sp, fontWeight = FontWeight.Bold,
                                    modifier = Modifier.padding(horizontal = 10.dp, vertical = 3.dp))
                            }
                        }
                    }
                    Text("NetShield level", color = colors.subtext, fontSize = 13.sp, modifier = Modifier.padding(top = 8.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.padding(top = 6.dp)) {
                        listOf("Off", "Malware", "Ads+trackers").forEachIndexed { idx, label ->
                            Surface(
                                shape = RoundedCornerShape(50),
                                color = if (idx == 0) colors.primary else colors.surfaceVariant
                            ) {
                                Text(
                                    label,
                                    color = if (idx == 0) colors.onPrimary else colors.subtext,
                                    fontSize = 12.sp, fontWeight = FontWeight.SemiBold,
                                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 6.dp)
                                )
                            }
                        }
                    }
                    SettingSwitchRow("VPN Accelerator", "Split-TCP throughput boost (paid).", false, enabled = false, onChange = {})
                    SettingSwitchRow("Moderate NAT", "Deterministic NAT for gaming/P2P (paid).", false, enabled = false, onChange = {})
                    SettingSwitchRow("Port forwarding", "Inbound port via NAT-PMP (paid).", false, enabled = false, onChange = {})
                    if (isFreePlan) {
                        Text("Locked on Proton Free — Proton serves defaults (NetShield off, random NAT).",
                            color = colors.subtext, fontSize = 12.sp)
                    }
                }
            }
        }

        // Split tunneling
        item {
            Surface(shape = RoundedCornerShape(16.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp)) {
                    Text("Split tunneling", fontWeight = FontWeight.Bold, color = colors.onSurface)
                    SettingSwitchRow(
                        "Exclude apps from VPN",
                        "Checked apps bypass the tunnel (local banking, LAN devices…). Applies on next connect.",
                        splitEnabled, onChange = onSplitEnabled
                    )
                    if (splitEnabled && excludedApps.isNotEmpty()) {
                        Text("${excludedApps.size} app(s) excluded", color = colors.accent, fontSize = 12.sp)
                    }
                }
            }
        }
        if (splitEnabled) {
            items(apps) { app ->
                Surface(shape = RoundedCornerShape(12.dp), color = colors.surface, modifier = Modifier.fillMaxWidth()) {
                    Row(
                        modifier = Modifier.fillMaxWidth().clickable { onToggleApp(app.pkg) }.padding(horizontal = 12.dp, vertical = 4.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Checkbox(checked = app.pkg in excludedApps, onCheckedChange = { onToggleApp(app.pkg) })
                        Column {
                            Text(app.label, color = colors.onSurface, fontSize = 14.sp)
                            Text(app.pkg, color = colors.subtext, fontSize = 11.sp)
                        }
                    }
                }
            }
        }

        item {
            Text(
                "pVPN for Android 0.1.0 · lightweight Go-core Proton client · GPL-3.0",
                color = colors.subtext, fontSize = 12.sp,
                modifier = Modifier.padding(8.dp)
            )
        }
    }
}

// ---------------------------------------------------------------------------
// Bottom capsule navigation (Home / Profiles / Settings)
// ---------------------------------------------------------------------------

@Composable
private fun BottomCapsule(current: Tab, onSelect: (Tab) -> Unit) {
    val colors = PvPalette.colors
    Box(
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 12.dp),
        contentAlignment = Alignment.Center
    ) {
        Surface(shape = RoundedCornerShape(50), color = colors.surface, shadowElevation = 6.dp) {
            Row(modifier = Modifier.padding(6.dp), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                CapsuleTab("⌂", "Home", current == Tab.HOME) { onSelect(Tab.HOME) }
                CapsuleTab("▤", "Profiles", current == Tab.PROFILES) { onSelect(Tab.PROFILES) }
                CapsuleTab("⚙", "Settings", current == Tab.SETTINGS) { onSelect(Tab.SETTINGS) }
            }
        }
    }
}

@Composable
private fun CapsuleTab(icon: String, label: String, selected: Boolean, onClick: () -> Unit) {
    val colors = PvPalette.colors
    Surface(
        shape = RoundedCornerShape(50),
        color = if (selected) colors.primary else colors.surface,
        modifier = Modifier.clickable { onClick() }
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 18.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically
        ) {
            Text(icon, fontSize = 16.sp, color = if (selected) colors.onPrimary else colors.subtext)
            Spacer(Modifier.size(6.dp))
            Text(
                label,
                color = if (selected) colors.onPrimary else colors.subtext,
                fontWeight = FontWeight.Bold, fontSize = 14.sp
            )
        }
    }
}
