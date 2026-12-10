package com.pvpn.android

import android.content.Intent
import android.net.VpnService
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import org.json.JSONObject
import pvpnmobile.Client
import pvpnmobile.Pvpnmobile

/**
 * Holds the single Go bridge client for the process. The Activity
 * creates it (rehydrated from the encrypted session store); the
 * VpnService uses the same instance so StartTunnel/StopTunnel operate
 * on one tunnel.
 */
object GoBridge {
    var client: Client? = null
}

/** UI-visible tunnel state, written by [PvService], read by Compose. */
object TunnelState {
    var connectedServer by mutableStateOf<String?>(null)
    var connecting by mutableStateOf(false)
    var error by mutableStateOf<String?>(null)
}

/**
 * android.net.VpnService for the single "pvpn" tunnel, backed by the
 * wireguard-go device inside the Go bridge library (one Go runtime —
 * see android/mobilebridge/tunnel.go for why the separate
 * wireguard-android tunnel library is not used).
 *
 * Flow: extras carry the WireGuard params from ConnectConfig; this
 * service establishes the TUN, hands its fd to Go, then protect()s the
 * device's UDP sockets (fds peeked from Go) so handshake traffic is not
 * routed into the tunnel itself.
 */
class PvService : VpnService() {

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        // stopService() alone does not stop a system-bound VpnService:
        // the system keeps it bound while the VPN network is up, so
        // teardown must be driven from inside (close device -> TUN
        // drops -> system unbinds -> onDestroy -> stopSelf completes).
        if (intent?.action == ACTION_STOP) {
            GoBridge.client?.stopTunnel()
            TunnelState.connectedServer = null
            TunnelState.connecting = false
            stopSelf()
            return START_NOT_STICKY
        }
        val priv = intent?.getStringExtra(EXTRA_PRIVATE_KEY).orEmpty()
        val pub = intent?.getStringExtra(EXTRA_PUBLIC_KEY).orEmpty()
        val endpoint = intent?.getStringExtra(EXTRA_ENDPOINT).orEmpty()
        val server = intent?.getStringExtra(EXTRA_SERVER).orEmpty()
        val address = intent?.getStringExtra(EXTRA_ADDRESS) ?: "10.2.0.2/32"
        val dns = intent?.getStringExtra(EXTRA_DNS) ?: "10.2.0.1"
        val mtu = intent?.getIntExtra(EXTRA_MTU, 1420) ?: 1420

        TunnelState.connecting = true
        TunnelState.error = null
        // Blocking bridge calls + protect polling: keep off the main thread.
        Thread { startTunnel(priv, pub, endpoint, server, address, dns, mtu) }.start()
        return START_STICKY
    }

    private fun startTunnel(
        priv: String, pub: String, endpoint: String, server: String,
        address: String, dns: String, mtu: Int
    ) {
        val client = GoBridge.client ?: try {
            Pvpnmobile.newClient("").also { GoBridge.client = it }
        } catch (e: Exception) {
            fail("bridge init failed: ${e.message}")
            return
        }

        val builder = Builder()
            .setSession("pvpn")
            .setBlocking(true) // kill-switch semantics: drop, never leak
            .setMtu(mtu)
        val addrParts = address.split("/")
        builder.addAddress(addrParts[0], addrParts.getOrElse(1) { "32" }.toInt())
        builder.addDnsServer(dns)
        builder.addRoute("0.0.0.0", 0)

        val pfd = builder.establish()
        if (pfd == null) {
            fail("failed to establish TUN")
            return
        }

        val res = JSONObject(client.startTunnel(priv, pub, endpoint, pfd.detachFd().toLong()))
        if (!res.optBoolean("ok")) {
            fail(res.optString("error"))
            return
        }

        // Protect the device's UDP sockets so its own traffic bypasses
        // the TUN. Go peeks the fds after bind.Open; poll briefly.
        var p4 = false
        var p6 = false
        for (i in 0 until 50) {
            val fds = JSONObject(client.tunnelSocketFds())
            val fd4 = fds.optInt("fd4", -1)
            val fd6 = fds.optInt("fd6", -1)
            if (fd4 >= 0 && !p4) {
                protect(fd4)
                p4 = true
            }
            if (fd6 >= 0 && !p6) {
                protect(fd6)
                p6 = true
            }
            if (p4 && (p6 || i >= 20)) break
            Thread.sleep(100)
        }

        TunnelState.connectedServer = server
        TunnelState.connecting = false
    }

    private fun fail(msg: String) {
        TunnelState.error = msg
        TunnelState.connecting = false
        TunnelState.connectedServer = null
        stopSelf()
    }

    override fun onRevoke() {
        GoBridge.client?.stopTunnel()
        TunnelState.connectedServer = null
        TunnelState.connecting = false
        stopSelf()
        super.onRevoke()
    }

    override fun onDestroy() {
        GoBridge.client?.stopTunnel()
        TunnelState.connectedServer = null
        TunnelState.connecting = false
        super.onDestroy()
    }

    companion object {
        const val ACTION_STOP = "pvpn.STOP"
        const val EXTRA_PRIVATE_KEY = "pvpn.private_key"
        const val EXTRA_PUBLIC_KEY = "pvpn.public_key"
        const val EXTRA_ENDPOINT = "pvpn.endpoint"
        const val EXTRA_SERVER = "pvpn.server"
        const val EXTRA_ADDRESS = "pvpn.address"
        const val EXTRA_DNS = "pvpn.dns"
        const val EXTRA_MTU = "pvpn.mtu"
    }
}
