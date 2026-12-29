package persona.feature.settings

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.res.stringResource
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import persona.core.contracts.api.DeviceSettings
import persona.core.designsystem.LocalAppFeedback

internal const val BrowserQrLoginFeature = "browser_qr_login"
internal const val BrowserQrMatchFeature = "browser_qr_match"

/**
 * Shared availability rule for the browser sign-in QR scanner on both the Settings home shortcut
 * and the Devices page: non-demo, paired, a [DeviceSettings] API is wired, and the hub advertises
 * browser QR sign-in (`browser_qr_match` or `browser_qr_login`).
 */
internal fun browserLoginScanAvailable(
    connect: DeviceSettings?,
    features: Set<String>,
    paired: Boolean = true,
    demo: Boolean = false,
): Boolean =
    !demo && paired && connect != null &&
        (BrowserQrMatchFeature in features || BrowserQrLoginFeature in features)

internal fun browserLoginScanOptions(): ScanOptions =
    ScanOptions()
        .setCaptureActivity(PairingScanActivity::class.java)
        .addExtra(PairingScanActivity.DisablePhoto, true)
        .setOrientationLocked(false)
        .setDesiredBarcodeFormats(ScanOptions.QR_CODE)
        .setPrompt("")
        .setBeepEnabled(false)

/**
 * Owns the browser sign-in QR scanner launcher and [BrowserLoginApproval] confirmation dialog so
 * `SettingsHomePage` and `DevicesPage` share one implementation without duplicating state or logic.
 */
@Composable
internal fun rememberBrowserLoginScanner(connect: DeviceSettings?): () -> Unit {
    val feedback = LocalAppFeedback.current
    val invalidBrowserLogin = stringResource(R.string.settings_browser_login_invalid)
    var loginRequest by remember(connect) { mutableStateOf<BrowserLoginRequest?>(null) }
    val scanner = rememberLauncherForActivityResult(ScanContract()) { result ->
        result.contents?.let { value ->
            val request = browserLoginRequest(value)
            if (request != null) loginRequest = request
            else feedback?.notice(invalidBrowserLogin)
        }
    }
    val scope = rememberCoroutineScope()
    loginRequest?.let { request ->
        if (connect != null) {
            BrowserLoginApproval(connect, request, scope) {
                if (loginRequest == request) loginRequest = null
            }
        }
    }
    return { scanner.launch(browserLoginScanOptions()) }
}
