package com.pvpn.android

import android.app.Activity
import android.content.Intent
import android.net.VpnService
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject
import pvpnmobile.Pvpnmobile

private data class Server(
    val name: String,
    val country: String,
    val city: String,
    val load: Int
)

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            MaterialTheme {
                PvpnApp()
            }
        }
    }
}

@Composable
private fun PvpnApp() {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val store = remember { SecureStore(context) }

    // The Go client holds the session in memory. On cold start it is
    // rehydrated from the Keystore-encrypted blob; a corrupt blob just
    // means "log in again".
    val client = remember {
        val saved = store.load()
        val created = try {
            Pvpnmobile.newClient(saved ?: "")
        } catch (e: Exception) {
            store.clear()
            Pvpnmobile.newClient("")
        }
        GoBridge.client = created // shared with PvService (same process)
        created
    }

    var loggedIn by remember { mutableStateOf(client.isAuthenticated) }
    var needs2fa by remember { mutableStateOf(false) }
    var accountLabel by remember { mutableStateOf("") }
    var servers by remember { mutableStateOf<List<Server>>(emptyList()) }
    // Tunnel state lives in TunnelState (written by PvService).
    val connectedServer = TunnelState.connectedServer
    var busy by remember { mutableStateOf(false) }
    var status by remember { mutableStateOf("") }

    fun persist() = store.save(client.sessionJSON())

    fun fail(msg: String) {
        status = msg
    }

    // Runs [block] (a bridge call returning the JSON envelope) on IO,
    // persists any rotated tokens, and returns the parsed envelope.
    suspend fun bridge(block: () -> String): JSONObject =
        withContext(Dispatchers.IO) {
            val env = JSONObject(block())
            persist()
            env
        }

    fun loadAccountAndServers() {
        scope.launch {
            busy = true
            try {
                val acc = bridge { client.accountInfo() }
                if (acc.optBoolean("ok")) {
                    val plan = acc.optString("plan_title")
                    val tier = acc.optInt("max_tier")
                    val free = acc.optBoolean("is_free")
                    accountLabel = if (free) "Proton Free (Tier 0 servers only)"
                    else "$plan · max tier $tier"
                }
                val res = bridge { client.servers() }
                if (!res.optBoolean("ok")) {
                    fail(res.optString("error"))
                    return@launch
                }
                val arr = res.optJSONArray("servers") ?: return@launch
                val list = mutableListOf<Server>()
                for (i in 0 until arr.length()) {
                    val s = arr.getJSONObject(i)
                    list.add(
                        Server(
                            name = s.optString("name"),
                            country = s.optString("country"),
                            city = s.optString("city"),
                            load = s.optInt("load")
                        )
                    )
                }
                servers = list
                // Tunnel state is TunnelState's; it survives here unchanged.
                status = if (list.isEmpty()) "No servers available for this account."
                else "${list.size} servers"
            } catch (e: Exception) {
                fail(e.message ?: "network error")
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
                    fail(res.optString("error"))
                    return@launch
                }
                // Hand the WireGuard params to PvService, which establishes
                // the TUN and starts the in-Go wireguard device.
                val intent = Intent(context, PvService::class.java).apply {
                    putExtra(PvService.EXTRA_PRIVATE_KEY, res.optString("private_key"))
                    putExtra(PvService.EXTRA_PUBLIC_KEY, res.optString("public_key"))
                    putExtra(PvService.EXTRA_ENDPOINT, res.optString("endpoint"))
                    putExtra(PvService.EXTRA_SERVER, serverName)
                    putExtra(PvService.EXTRA_ADDRESS, res.optString("address", "10.2.0.2/32"))
                    putExtra(PvService.EXTRA_DNS, res.optString("dns", "10.2.0.1"))
                    putExtra(PvService.EXTRA_MTU, res.optInt("mtu", 1420))
                }
                context.startService(intent)
                status = "Connecting to $serverName…"
            } catch (e: Exception) {
                fail(e.message ?: "connect failed")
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
            fail("VPN permission denied")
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

    fun disconnect() {
        scope.launch {
            busy = true
            try {
                // Ask the service itself to tear down (stopService does
                // not stop a system-bound VpnService).
                context.startService(
                    Intent(context, PvService::class.java).setAction(PvService.ACTION_STOP)
                )
                TunnelState.connectedServer = null
                status = "Disconnected"
            } catch (e: Exception) {
                fail(e.message ?: "disconnect failed")
            } finally {
                busy = false
            }
        }
    }

    fun logout() {
        scope.launch {
            busy = true
            try {
                context.startService(
                    Intent(context, PvService::class.java).setAction(PvService.ACTION_STOP)
                )
                withContext(Dispatchers.IO) { client.logout() }
                store.clear()
                loggedIn = false
                needs2fa = false
                servers = emptyList()
                TunnelState.connectedServer = null
                accountLabel = ""
                status = "Logged out"
            } catch (e: Exception) {
                fail(e.message ?: "logout failed")
            } finally {
                busy = false
            }
        }
    }

    LaunchedEffect(Unit) {
        if (loggedIn) loadAccountAndServers()
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(16.dp)
    ) {
        Text("pVPN", style = MaterialTheme.typography.headlineMedium)
        Text(
            "Lightweight Proton VPN client",
            style = MaterialTheme.typography.bodyMedium
        )
        Spacer(Modifier.height(16.dp))

        if (!loggedIn) {
            var email by remember { mutableStateOf("") }
            var password by remember { mutableStateOf("") }
            var code by remember { mutableStateOf("") }

            if (needs2fa) {
                Text("Two-factor code required", style = MaterialTheme.typography.titleMedium)
                Spacer(Modifier.height(8.dp))
                OutlinedTextField(
                    value = code,
                    onValueChange = { code = it },
                    label = { Text("TOTP code") },
                    modifier = Modifier.fillMaxWidth()
                )
                Spacer(Modifier.height(8.dp))
                Button(
                    onClick = {
                        scope.launch {
                            busy = true
                            try {
                                val res = bridge { client.submit2FA(code) }
                                if (res.optBoolean("ok")) {
                                    needs2fa = false
                                    loggedIn = true
                                    status = "Logged in"
                                    loadAccountAndServers()
                                } else {
                                    fail(res.optString("error"))
                                }
                            } catch (e: Exception) {
                                fail(e.message ?: "2FA failed")
                            } finally {
                                busy = false
                            }
                        }
                    },
                    enabled = !busy && code.isNotBlank()
                ) { Text("Verify") }
            } else {
                OutlinedTextField(
                    value = email,
                    onValueChange = { email = it },
                    label = { Text("Email / username") },
                    modifier = Modifier.fillMaxWidth()
                )
                Spacer(Modifier.height(8.dp))
                OutlinedTextField(
                    value = password,
                    onValueChange = { password = it },
                    label = { Text("Password") },
                    visualTransformation = PasswordVisualTransformation(),
                    modifier = Modifier.fillMaxWidth()
                )
                Spacer(Modifier.height(12.dp))
                Button(
                    onClick = {
                        scope.launch {
                            busy = true
                            try {
                                val res = bridge { client.login(email.trim(), password) }
                                if (!res.optBoolean("ok")) {
                                    fail(res.optString("error"))
                                    return@launch
                                }
                                needs2fa = res.optBoolean("needs2fa")
                                if (!needs2fa) {
                                    loggedIn = true
                                    status = "Logged in"
                                    loadAccountAndServers()
                                }
                            } catch (e: Exception) {
                                fail(e.message ?: "login failed")
                            } finally {
                                busy = false
                            }
                        }
                    },
                    enabled = !busy && email.isNotBlank() && password.isNotBlank()
                ) { Text("Log in") }
            }
        } else {
            Row(modifier = Modifier.fillMaxWidth()) {
                Text(
                    accountLabel.ifBlank { "Account" },
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.weight(1f)
                )
                TextButton(onClick = { loadAccountAndServers() }, enabled = !busy) {
                    Text("Refresh")
                }
                TextButton(onClick = { logout() }, enabled = !busy) {
                    Text("Log out")
                }
            }
            Spacer(Modifier.height(8.dp))

            if (connectedServer != null) {
                Text("Connected: $connectedServer", style = MaterialTheme.typography.titleMedium)
                Spacer(Modifier.height(8.dp))
                Button(onClick = { disconnect() }, enabled = !busy) {
                    Text("Disconnect")
                }
                Spacer(Modifier.height(16.dp))
                Text("Tap a server below to switch.", style = MaterialTheme.typography.bodySmall)
            } else {
                Text("Tap a server to connect.", style = MaterialTheme.typography.bodyMedium)
            }
            Spacer(Modifier.height(8.dp))

            LazyColumn(modifier = Modifier.fillMaxWidth()) {
                items(servers) { s ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable(enabled = !busy) { connect(s.name) }
                            .padding(vertical = 10.dp)
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(s.name, style = MaterialTheme.typography.titleSmall)
                            Text(
                                listOf(s.city, s.country).filter { it.isNotBlank() }.joinToString(", "),
                                style = MaterialTheme.typography.bodySmall
                            )
                        }
                        Text("${s.load}%", style = MaterialTheme.typography.bodyMedium)
                    }
                }
            }
        }

        Spacer(Modifier.height(16.dp))
        if (busy) {
            CircularProgressIndicator()
            Spacer(Modifier.height(8.dp))
        }
        val shownStatus = TunnelState.error ?: status
        if (shownStatus.isNotBlank()) {
            Text(shownStatus, style = MaterialTheme.typography.bodyMedium)
        }
    }
}
