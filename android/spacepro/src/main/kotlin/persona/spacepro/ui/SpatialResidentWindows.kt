package persona.spacepro.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import persona.spacepro.R
import persona.spacepro.state.MicroAnchorProjection
import persona.spacepro.state.MicroAnchorState
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState

private fun SpatialUiState.toMicroAnchorState(): MicroAnchorState = MicroAnchorProjection.from(
    state = this,
    listening = voiceState.isListening,
    receivedAudibleFrame = voiceState.audibleFrameReceived,
)

/** The resident side anchor: status at a glance, hold to speak, a short pinch opens Overview. */
@Composable
internal fun MicroAnchorWindow(controller: SpatialAppController) {
    val resident = controller.residentAssistant
    val context = LocalContext.current
    val anchorFlow = remember(controller) { controller.state.map { it.toMicroAnchorState() }.distinctUntilChanged() }
    val anchor by anchorFlow.collectAsState(initial = remember(controller) { controller.state.value.toMicroAnchorState() })
    val undoFlow = remember(resident) { resident.state.map { it.undoPending }.distinctUntilChanged() }
    val undoPending by undoFlow.collectAsState(initial = remember(resident) { resident.state.value.undoPending })
    val lifecycleOwner = LocalLifecycleOwner.current

    DisposableEffect(resident, lifecycleOwner) {
        val observer = LifecycleEventObserver { _, _ ->
            resident.onAnchorVisible(lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED))
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose {
            lifecycleOwner.lifecycle.removeObserver(observer)
            resident.onAnchorVisible(null)
        }
    }

    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.TopCenter) {
        SpatialMicroAnchor(
            state = anchor,
            onHoldStart = { resident.onHoldStart(context) },
            onHoldEnd = { heldMs -> resident.onHoldEnd(context, heldMs) },
            onHoldCancel = resident::onHoldCancel,
            undoLabel = if (undoPending) stringResource(R.string.spacepro_resident_undo) else null,
            onUndo = resident::undoPendingCommand,
            contentDescription = pluralStringResource(
                R.plurals.spacepro_resident_anchor_description,
                anchor.pendingCount,
                anchor.pendingCount,
            ),
        )
    }
}

/** The one resident card. It reports itself as shown only after its content was really drawn. */
@Composable
internal fun PopupCardWindow(controller: SpatialAppController) {
    val resident = controller.residentAssistant
    val state by resident.state.collectAsState()
    val card = state.router.activeCard ?: return
    val item = card.item
    var drawn by remember(item.id, card.openedAtMs) { mutableStateOf(false) }
    val lifecycleOwner = LocalLifecycleOwner.current
    LaunchedEffect(item.id, card.openedAtMs, drawn) {
        if (drawn && lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED)) {
            resident.reportCardDrawn(item.id)
        }
    }
    val palette = LocalSpatialPalette.current
    val context = LocalContext.current
    Column(
        modifier = Modifier
            .fillMaxSize()
            .drawWithContent {
                drawContent()
                if (!drawn) drawn = true
            }
            .adaptiveGlassSurface(fill = palette.windowGlass, rim = palette.rimLight, radius = SpatialTokens.WindowRadius)
            .padding(SpatialTokens.CardInset),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = popupTitle(item),
            style = spatialTitleStyle(),
            color = PicoTheme.colorScheme.labelPrimary,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.fillMaxWidth().semantics { heading() },
        )
        Text(
            text = popupBody(item),
            style = spatialBodyStyle(),
            color = PicoTheme.colorScheme.labelSecondary,
            maxLines = 4,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f).fillMaxWidth(),
        )
        Text(
            text = when {
                state.checking -> stringResource(R.string.spacepro_resident_checking)
                item.approvable -> stringResource(R.string.spacepro_resident_pinch_only)
                else -> stringResource(R.string.spacepro_resident_open_to_answer)
            },
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 2,
        )
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy, Alignment.End),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            val enabled = !state.checking
            CardButton(stringResource(R.string.spacepro_resident_later), enabled) {
                resident.respondToCard(item.id, PopupResponse.Snooze)
            }
            if (item.approvable) {
                CardButton(stringResource(R.string.spacepro_resident_open), enabled) { resident.openCard(context, item) }
                CardButton(stringResource(R.string.spacepro_resident_deny), enabled) {
                    resident.respondToCard(item.id, PopupResponse.Deny)
                }
                CardButton(stringResource(R.string.spacepro_resident_approve), enabled, primary = true) {
                    resident.respondToCard(item.id, PopupResponse.Approve)
                }
            } else {
                CardButton(stringResource(R.string.spacepro_resident_open), enabled, primary = true) {
                    resident.openCard(context, item)
                }
            }
        }
    }
}

@Composable
private fun popupTitle(item: PopupItem): String = when {
    item.secret -> stringResource(R.string.spacepro_resident_secret_title)
    item.kind == SpatialPopupCardRouter.BACKLOG_SUMMARY_KIND -> {
        val count = item.title.toIntOrNull() ?: 0
        pluralStringResource(R.plurals.spacepro_resident_backlog_title, count, count)
    }
    else -> item.title
}

@Composable
private fun popupBody(item: PopupItem): String = when {
    item.secret -> stringResource(R.string.spacepro_resident_secret_body)
    item.kind == SpatialPopupCardRouter.BACKLOG_SUMMARY_KIND -> stringResource(R.string.spacepro_resident_backlog_body)
    else -> item.body
}

@Composable
private fun CardButton(label: String, enabled: Boolean, primary: Boolean = false, onClick: () -> Unit) {
    val palette = LocalSpatialPalette.current
    Button(
        onClick = onClick,
        enabled = enabled,
        size = ButtonDefaults.Regular,
        modifier = Modifier.spatialHitTarget(),
        colors = ButtonDefaults.buttonColors(
            containerColor = if (primary) palette.accent else palette.controlFill,
            contentColor = if (primary) PicoTheme.colorScheme.labelPrimaryLight else palette.primaryInk,
        ),
    ) {
        Text(text = label, style = spatialBodyStyle(), maxLines = 1)
    }
}

/** The minimal command bar: what was heard, what became of it, and undo while there is still something to undo. */
@Composable
internal fun CommandBarWindow(controller: SpatialAppController) {
    val resident = controller.residentAssistant
    val state by resident.state.collectAsState()
    val voiceFlow = remember(controller) { controller.state.map { it.voiceState }.distinctUntilChanged() }
    val voice by voiceFlow.collectAsState(initial = remember(controller) { controller.state.value.voiceState })
    val context = LocalContext.current
    SpatialCommandBar(
        state = state.bar,
        onExpand = { resident.expandCommandBar(context) },
        onUndo = resident::undoPendingCommand,
        onAutoCollapse = resident::dismissCommandBar,
        phaseLabel = when (state.bar.phase) {
            SpatialCommandBarPhase.Hidden, SpatialCommandBarPhase.Result -> ""
            SpatialCommandBarPhase.Sending -> stringResource(R.string.spacepro_resident_recognizing)
            SpatialCommandBarPhase.Listening -> when {
                state.wakeGreeting -> stringResource(R.string.spacepro_resident_wake_heard)
                !voice.audibleFrameReceived -> stringResource(R.string.spacepro_resident_waiting_for_mic)
                voice.micShared -> stringResource(R.string.spacepro_resident_listening_shared)
                else -> stringResource(R.string.spacepro_resident_listening)
            }
        },
        expandLabel = stringResource(R.string.spacepro_resident_expand),
        undoLabel = stringResource(R.string.spacepro_resident_undo),
    )
}
