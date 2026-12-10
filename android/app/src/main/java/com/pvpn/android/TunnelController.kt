package com.pvpn.android

import android.content.Context
import com.wireguard.android.backend.GoBackend
import com.wireguard.android.backend.Tunnel
import com.wireguard.config.Config

/**
 * Owns the single WireGuard tunnel ("pvpn") via the official WireGuard
 * Android tunnel library's GoBackend: a userspace wireguard-go behind
 * android.net.VpnService, no root required. The library builds the
 * VpnService.Builder itself from the parsed [Config] (addresses, DNS,
 * routes, MTU), including blocking-mode "kill switch" semantics for a
 * single full-tunnel peer.
 *
 * Plain WireGuard/UDP only in this MVP. Stealth (WireGuard-over-TLS)
 * needs Proton's custom wireguard-go bind and is a later phase.
 */
class TunnelController(context: Context) {
    private val backend = GoBackend(context.applicationContext)

    private val tunnel = object : Tunnel {
        override fun getName(): String = NAME
        override fun onStateChange(newState: Tunnel.State) {
            // State is observed by the UI through connect/disconnect
            // results and backend.getRunningTunnelNames().
        }
    }

    @Throws(Exception::class)
    fun connect(wgQuickConfig: String) {
        val config = Config.parse(wgQuickConfig.byteInputStream(Charsets.UTF_8))
        backend.setState(tunnel, Tunnel.State.UP, config)
    }

    @Throws(Exception::class)
    fun disconnect() {
        backend.setState(tunnel, Tunnel.State.DOWN, null)
    }

    fun isUp(): Boolean = backend.getRunningTunnelNames().contains(NAME)

    private companion object {
        // Tunnel names are capped at 15 chars by the library.
        const val NAME = "pvpn"
    }
}
