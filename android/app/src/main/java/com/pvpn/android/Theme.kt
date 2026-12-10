package com.pvpn.android

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

/**
 * Central palette tokens. ALL colors in the UI come from [PvColors] —
 * change a value here (or add a preset) and every screen follows; no
 * screen code hardcodes colors. The active preset is user-selectable
 * in Settings and persisted; see [PvTheme].
 */
data class PvColors(
    val background: Color,
    val surface: Color,
    val surfaceVariant: Color,
    val onBackground: Color,
    val onSurface: Color,
    val subtext: Color,
    val primary: Color,        // connect buttons, highlights
    val onPrimary: Color,
    val accent: Color,         // secondary highlights, links
    val success: Color,        // protected state, low load
    val warning: Color,        // unprotected state, mid load
    val error: Color,          // red boxes, high load
    val onError: Color
)

val Dracula = PvColors(
    background = Color(0xFF282A36),
    surface = Color(0xFF343746),
    surfaceVariant = Color(0xFF44475A),
    onBackground = Color(0xFFF8F8F2),
    onSurface = Color(0xFFF8F8F2),
    subtext = Color(0xFF6272A4),
    primary = Color(0xFFBD93F9),
    onPrimary = Color(0xFF282A36),
    accent = Color(0xFF8BE9FD),
    success = Color(0xFF50FA7B),
    warning = Color(0xFFFFB86C),
    error = Color(0xFFFF5555),
    onError = Color(0xFF282A36)
)

val RosePine = PvColors(
    background = Color(0xFF191724),
    surface = Color(0xFF1F1D2E),
    surfaceVariant = Color(0xFF26233A),
    onBackground = Color(0xFFE0DEF4),
    onSurface = Color(0xFFE0DEF4),
    subtext = Color(0xFF908CAA),
    primary = Color(0xFFC4A7E7),
    onPrimary = Color(0xFF191724),
    accent = Color(0xFF9CCFD8),
    success = Color(0xFF9CCFD8),
    warning = Color(0xFFF6C177),
    error = Color(0xFFEB6F92),
    onError = Color(0xFF191724)
)

val ThemePresets = mapOf(
    "dracula" to ("Dracula" to Dracula),
    "rosepine" to ("Rosé Pine" to RosePine)
)

/** Current palette, readable from any screen. Set by [PvTheme]. */
object PvPalette {
    var colors: PvColors = Dracula
}

@Composable
fun PvTheme(themeName: String, content: @Composable () -> Unit) {
    val colors = ThemePresets[themeName]?.second ?: Dracula
    PvPalette.colors = colors
    MaterialTheme(
        colorScheme = darkColorScheme(
            primary = colors.primary,
            onPrimary = colors.onPrimary,
            secondary = colors.accent,
            background = colors.background,
            onBackground = colors.onBackground,
            surface = colors.surface,
            onSurface = colors.onSurface,
            surfaceVariant = colors.surfaceVariant,
            onSurfaceVariant = colors.subtext,
            error = colors.error,
            onError = colors.onError
        ),
        content = content
    )
}
