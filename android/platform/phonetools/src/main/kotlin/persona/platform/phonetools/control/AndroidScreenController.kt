package persona.platform.phonetools.control

import android.accessibilityservice.AccessibilityService
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.SystemClock
import android.view.Display
import android.view.accessibility.AccessibilityNodeInfo
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.isActive
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import kotlin.math.roundToInt

/**
 * [ScreenPort] on the phone's default display, driven through [PhoneControlAccessibilityService]: it reads the
 * windows the person sees and acts on them in the foreground. Verification codes come from the in-memory
 * [NotificationBuffer]. A call while the service is not connected fails with `accessibility_offline`.
 */
internal class AndroidScreenController(
    private val context: Context,
    private val notifications: NotificationBuffer,
    private val serviceProvider: () -> PhoneControlAccessibilityService? = { PhoneControlAccessibilityService.instance.value },
) : ScreenPort {

    private val nodeCache = ConcurrentHashMap<String, List<CollectedNode>>()

    @Volatile
    private var textTarget: TextObservation? = null

    private fun requireA11y(): PhoneControlAccessibilityService =
        serviceProvider() ?: throw PhoneControlException("accessibility_offline", "Accessibility service is not connected")

    override suspend fun captureSnapshot(
        includeScreenshot: Boolean,
        screenshotMaxEdge: Int,
        screenshotQuality: Int,
    ): ScreenSnapshot = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        textTarget = null
        val observedAt = SystemClock.elapsedRealtime()
        val editor = a11y.activeEditor()
        val width = context.resources.displayMetrics.widthPixels
        val height = context.resources.displayMetrics.heightPixels
        var collected: CollectedScreen
        var topPkg: String?
        var attempt = 0
        var windowId: Int?
        var imeBounds: List<List<Int>>
        while (true) {
            val windows = a11y.windowsOnDisplay(Display.DEFAULT_DISPLAY)
            imeBounds = ScreenTreeCollector.imeBounds(windows)
            collected = ScreenTreeCollector.collect(
                windows = windows,
                width = width,
                height = height,
                ownPackage = context.packageName,
                imeVisible = imeBounds.isNotEmpty(),
            )
            // Some launchers and system screens expose no interactive window list; fall back to the active root.
            if (collected.nodes.isEmpty()) {
                val activeRoot = runCatching { a11y.rootInActiveWindow }.getOrNull()
                if (activeRoot != null) {
                    val fromRoot = ScreenTreeCollector.collectFromRootNode(activeRoot, width, height, collected.imeVisible)
                    if (fromRoot.nodes.isNotEmpty() || fromRoot.topPackage != null) {
                        collected = fromRoot
                    }
                }
            }
            topPkg = collected.topPackage
                ?: runCatching { a11y.rootInActiveWindow?.packageName?.toString() }.getOrNull()
            windowId = topPkg?.let { windows.textWindow(it) }
            // A screen in transition can briefly report nothing: retry a couple of times before answering empty.
            if (collected.nodes.isNotEmpty() || !topPkg.isNullOrBlank() || attempt >= EMPTY_TREE_RETRY_COUNT) break
            attempt++
            delay(EMPTY_TREE_RETRY_DELAY_MS)
        }

        val snapshotId = "snap_${UUID.randomUUID().toString().take(8)}"
        if (!topPkg.isNullOrBlank() && topPkg != context.packageName && windowId != null) {
            val searchEditor = editor?.takeIf { collected.safeForSearch() }
            textTarget = TextObservation(snapshotId, topPkg, windowId, collected.uiHash, searchEditor, observedAt)
        }
        nodeCache.clear()
        val _ = nodeCache.put(snapshotId, collected.nodes)

        val capture = if (includeScreenshot) {
            a11y.captureScreenshotJpeg(Display.DEFAULT_DISPLAY, screenshotMaxEdge, screenshotQuality)
        } else {
            ScreenshotCaptureResult()
        }

        ScreenSnapshot(
            snapshotId = snapshotId,
            displayId = Display.DEFAULT_DISPLAY,
            width = width,
            height = height,
            topPackage = topPkg,
            elements = collected.nodes.map { it.element },
            visibleTexts = collected.visibleTexts,
            hasPasswordField = collected.hasPasswordField,
            uiHash = collected.uiHash,
            imeVisible = collected.imeVisible,
            imeBounds = imeBounds,
            windowDiagnostics = collected.diagnostics,
            screenshot = capture.payload,
            screenshotOmittedReason = capture.omittedReason,
        )
    }

    override suspend fun tapRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        if (!a11y.tapOutsideIme(Display.DEFAULT_DISPLAY, entry.element.centerX, entry.element.centerY)) {
            return@withContext ActionOutcome.Failed("Keyboard may cover this target; re-observe")
        }
        val route = tapRoute(entry, ancestorChain(entry.node))
        if (route is TapRoute.Click && route.node.performAction(AccessibilityNodeInfo.ACTION_CLICK)) {
            delay(ACTION_SETTLE_MS)
            return@withContext ActionOutcome.Ok("Clicked $ref (${entry.element.name.take(24)})")
        }
        val x = entry.element.centerX
        val y = entry.element.centerY
        val ok = a11y.tap(Display.DEFAULT_DISPLAY, x.toFloat(), y.toFloat())
        delay(ACTION_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Tapped $ref at ($x,$y)") else ActionOutcome.Failed("Failed to tap $ref")
    }

    override suspend fun tapXY(x: Int, y: Int): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = requireA11y().tap(Display.DEFAULT_DISPLAY, x.toFloat(), y.toFloat())
        delay(ACTION_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Tapped ($x,$y)") else ActionOutcome.Failed("Gesture cancelled")
    }

    override suspend fun doubleTapRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        val ok = a11y.doubleTap(Display.DEFAULT_DISPLAY, entry.element.centerX.toFloat(), entry.element.centerY.toFloat())
        delay(ACTION_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Double tapped $ref") else ActionOutcome.Failed("Double tap cancelled")
    }

    override suspend fun longPressRef(ref: String, snapshotId: String): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = resolveNode(ref, snapshotId) ?: return@withContext ActionOutcome.Failed("ref_expired:$ref")
        val ok = a11y.longPress(Display.DEFAULT_DISPLAY, entry.element.centerX.toFloat(), entry.element.centerY.toFloat())
        delay(LONG_PRESS_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Long pressed $ref") else ActionOutcome.Failed("Long press cancelled")
    }

    override suspend fun swipe(x1: Int, y1: Int, x2: Int, y2: Int, durationMs: Long): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = requireA11y().swipe(Display.DEFAULT_DISPLAY, x1.toFloat(), y1.toFloat(), x2.toFloat(), y2.toFloat(), durationMs)
        delay(SCROLL_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Swiped ($x1,$y1)->($x2,$y2)") else ActionOutcome.Failed("Swipe cancelled")
    }

    override suspend fun scroll(ref: String?, snapshotId: String?, down: Boolean): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val entry = if (ref != null && snapshotId != null) resolveNode(ref, snapshotId) else null
        val scrollable = entry?.node?.let { findScrollableAncestor(it) }
        if (scrollable != null) {
            val action = if (down) AccessibilityNodeInfo.ACTION_SCROLL_FORWARD else AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD
            if (scrollable.performAction(action)) {
                delay(SCROLL_SETTLE_MS)
                return@withContext ActionOutcome.Ok("Scrolled ${if (down) "down" else "up"}")
            }
        }
        val w = context.resources.displayMetrics.widthPixels
        val h = context.resources.displayMetrics.heightPixels
        val upper = (h * 0.28f).roundToInt()
        val lower = (h * 0.72f).roundToInt()
        val (y1, y2) = if (down) lower to upper else upper to lower
        val ok = a11y.swipe(Display.DEFAULT_DISPLAY, w / 2f, y1.toFloat(), w / 2f, y2.toFloat(), 360L)
        delay(SCROLL_SETTLE_MS)
        if (ok) ActionOutcome.Ok("Swiped to scroll ${if (down) "down" else "up"}") else ActionOutcome.Failed("Scroll failed")
    }

    override suspend fun inputText(
        ref: String?,
        snapshotId: String?,
        text: String,
        clearFirst: Boolean,
        authorize: (ActionRiskContext) -> Boolean,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        val failed = ActionOutcome.Failed("Text target unavailable or changed; hand to user")
        val target = textTarget?.takeIf { it.snapshotId == snapshotId } ?: return@withContext failed
        val nodes = nodeCache[snapshotId] ?: return@withContext failed
        val a11y = requireA11y()
        val actionContext = coroutineContext
        fun allowed(risk: ActionRiskContext) = actionContext.isActive && textTarget === target &&
            target.fresh(SystemClock.elapsedRealtime()) &&
            serviceProvider() === a11y && PhoneControlGateState.isMasterEnabled() && authorize(risk)
        fun freshScreen(): CollectedScreen? {
            val windows = a11y.windowsOnDisplay(Display.DEFAULT_DISPLAY)
            if (windows.textWindow(target.owner) != target.windowId) return null
            val metrics = context.resources.displayMetrics
            return ScreenTreeCollector.collect(windows, metrics.widthPixels, metrics.heightPixels, context.packageName)
                .takeIf { it.topPackage == target.owner && it.uiHash == target.uiHash }
        }
        try {
            val node = if (ref != null) {
                editableTarget(nodes, ref, { it.acceptsDirectText() }, ::findEditableDescendant)
                    ?: return@withContext failed
            } else {
                nodes.singleOrNull { it.element.editable && it.element.focused }?.node
            }
            val outcome = if (node != null) {
                val screen = freshScreen() ?: return@withContext failed
                val wasFocused = node.isFocused
                if (!node.refresh() || wasFocused != node.isFocused ||
                    (!wasFocused && screen.nodes.any { it.element.focused && it.element.editable })
                ) return@withContext failed
                fun valid(): Boolean {
                    if (!node.refresh() || node.windowId != target.windowId || node.packageName?.toString() != target.owner ||
                        !node.isEnabled || !node.isVisibleToUser || !node.acceptsDirectText() || node.isSensitiveField() ||
                        !safeTextTarget(node.inputType, node.targetLabel()) ||
                        a11y.windowsOnDisplay(Display.DEFAULT_DISPLAY).textWindow(target.owner) != target.windowId
                    ) return false
                    return allowed(ActionRiskContext("input_text", node.targetLabel(), node.viewIdResourceName.orEmpty(),
                        target.owner, screen.visibleTexts, screen.hasPasswordField))
                }
                // ACTION_SET_TEXT already replaces the entire value. Do not clear separately:
                // a failed second action would leave the original field empty.
                if (!valid() || wasFocused != node.isFocused ||
                    !a11y.setNodeText(node, text, clearFirst = false) { valid() && node.isFocused }
                ) return@withContext failed
                ActionOutcome.Ok("Entered text")
            } else {
                if (Build.VERSION.SDK_INT < 33 || ref != null || nodes.any { it.element.editable } ||
                    !a11y.commitSearch(target, text, ::allowed, ::freshScreen)
                ) return@withContext failed
                ActionOutcome.Ok("Text entry verified")
            }
            delay(TEXT_SETTLE_MS)
            outcome
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: RuntimeException) {
            failed
        } finally {
            if (textTarget === target) textTarget = null
        }
    }

    override suspend fun fillVerificationCode(
        ref: String?,
        snapshotId: String?,
        otpId: String?,
        appHint: String?,
        sinceMs: Long,
        clearFirst: Boolean,
    ): ActionOutcome = withContext(Dispatchers.IO) {
        val a11y = requireA11y()
        val node = resolveEditableNode(ref, snapshotId)
            ?: return@withContext ActionOutcome.Failed("No editable field found for verification code")
        fillOtpThenConsume(notifications, otpId = otpId, appHint = appHint, sinceMs = sinceMs) { code ->
            val ok = a11y.setNodeText(node, code, clearFirst)
            delay(TEXT_SETTLE_MS)
            ok
        }
    }

    override suspend fun pressBack(): ActionOutcome = globalAction(AccessibilityService.GLOBAL_ACTION_BACK, "Pressed Back", "Back action failed")

    override suspend fun pressHome(): ActionOutcome = globalAction(AccessibilityService.GLOBAL_ACTION_HOME, "Pressed Home", "Home action failed")

    override suspend fun pressRecents(): ActionOutcome =
        globalAction(AccessibilityService.GLOBAL_ACTION_RECENTS, "Opened Recents", "Recents action failed")

    private suspend fun globalAction(action: Int, done: String, failed: String): ActionOutcome = withContext(Dispatchers.IO) {
        val ok = requireA11y().performControlGlobalAction(action)
        delay(ACTION_SETTLE_MS)
        if (ok) ActionOutcome.Ok(done) else ActionOutcome.Failed(failed)
    }

    override suspend fun launchApp(packageOrName: String): ActionOutcome = withContext(Dispatchers.IO) {
        val query = packageOrName.trim()
        if (query.isEmpty()) {
            return@withContext ActionOutcome.Failed("launch_app requires params.app")
        }
        if (query.contains("://")) {
            return@withContext ActionOutcome.Failed("URI scheme deep links are forbidden; launch apps by package or app name only")
        }
        val pm = context.packageManager
        val resolvedPkg = if (pm.getLaunchIntentForPackage(query) != null) {
            query
        } else {
            listLaunchableApps().firstOrNull {
                it.label.equals(query, ignoreCase = true) ||
                    it.label.contains(query, ignoreCase = true) ||
                    it.packageName.equals(query, ignoreCase = true)
            }?.packageName
        } ?: return@withContext ActionOutcome.Failed("App not found: $query")
        val intent = pm.getLaunchIntentForPackage(resolvedPkg)
            ?: return@withContext ActionOutcome.Failed("App has no launcher activity: $resolvedPkg")
        val _ = intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        runCatching { context.startActivity(intent) }.exceptionOrNull()?.let {
            return@withContext ActionOutcome.Failed("Launch failed: ${it.message}")
        }
        delay(LAUNCH_SETTLE_MS)
        ActionOutcome.Ok("Launched $resolvedPkg")
    }

    override suspend fun listLaunchableApps(): List<LaunchableApp> = withContext(Dispatchers.IO) {
        val pm = context.packageManager
        val intent = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER)
        pm.queryIntentActivities(intent, 0)
            .map { info ->
                LaunchableApp(
                    packageName = info.activityInfo.packageName,
                    label = info.loadLabel(pm)?.toString()?.trim().orEmpty().ifBlank { info.activityInfo.packageName },
                )
            }
            .distinctBy { it.packageName }
            .sortedBy { it.label.lowercase() }
    }

    override suspend fun findLatestOtp(
        windowMs: Long,
        sinceMs: Long,
        appHint: String?,
        otpId: String?,
    ): ExtractedOtp? = notifications.findLatestOtp(windowMs = windowMs, sinceMs = sinceMs, appHint = appHint, otpId = otpId)

    override suspend fun consumeOtp(
        windowMs: Long,
        sinceMs: Long,
        appHint: String?,
        otpId: String?,
        consume: Boolean,
    ): ExtractedOtp? = notifications.consumeOtp(
        windowMs = windowMs,
        sinceMs = sinceMs,
        appHint = appHint,
        otpId = otpId,
        consume = consume,
    )

    override suspend fun waitMs(ms: Long) {
        delay(ms)
    }

    override fun clearCaches() {
        textTarget = null
        nodeCache.clear()
    }

    private fun nodesFor(snapshotId: String?): List<CollectedNode>? =
        if (snapshotId == null) nodeCache.values.firstOrNull() else nodeCache[snapshotId]

    private fun resolveNode(ref: String, snapshotId: String): CollectedNode? =
        nodesFor(snapshotId)?.let { findNodeByRef(it, ref) }

    private fun resolveEditableNode(ref: String?, snapshotId: String?): AccessibilityNodeInfo? =
        editableTarget(nodesFor(snapshotId), ref, isEditable = { it.isEditable }, editableDescendant = ::findEditableDescendant)

    private fun findEditableDescendant(root: AccessibilityNodeInfo): AccessibilityNodeInfo? {
        val queue = ArrayDeque<AccessibilityNodeInfo>()
        queue.add(root)
        var visited = 0
        while (queue.isNotEmpty() && visited++ < 32) {
            val cur = queue.removeFirst()
            if (cur.isEditable) return cur
            for (i in 0 until cur.childCount) {
                cur.getChild(i)?.let { queue.add(it) }
            }
        }
        return null
    }

    /** [node] and its ancestors, nearest first, as far up as a page's DOM can nest inside its WebView. */
    private fun ancestorChain(node: AccessibilityNodeInfo): List<AccessibilityNodeInfo> = buildList {
        var cur: AccessibilityNodeInfo? = node
        while (cur != null && size < MAX_ANCESTOR_DEPTH) {
            val _ = add(cur)
            cur = cur.parent
        }
    }

    private fun findScrollableAncestor(node: AccessibilityNodeInfo): AccessibilityNodeInfo? =
        findAncestor(node) { it.isScrollable }

    private inline fun findAncestor(node: AccessibilityNodeInfo, predicate: (AccessibilityNodeInfo) -> Boolean): AccessibilityNodeInfo? {
        var cur: AccessibilityNodeInfo? = node
        var depth = 0
        while (cur != null && depth++ < 8) {
            if (predicate(cur)) return cur
            cur = cur.parent
        }
        return null
    }

    private companion object {
        const val MAX_ANCESTOR_DEPTH = 64
        const val EMPTY_TREE_RETRY_COUNT = 2
        const val EMPTY_TREE_RETRY_DELAY_MS = 350L
        const val ACTION_SETTLE_MS = 220L
        const val LONG_PRESS_SETTLE_MS = 250L
        const val SCROLL_SETTLE_MS = 260L
        const val TEXT_SETTLE_MS = 180L
        const val LAUNCH_SETTLE_MS = 700L
    }
}

/** How `tap` with a ref reaches its element: an accessibility click on a node, or a tap gesture on the screen. */
internal sealed interface TapRoute {
    data class Click(val node: AccessibilityNodeInfo) : TapRoute

    data class Gesture(val x: Int, val y: Int) : TapRoute
}

/**
 * How `tap` reaches [entry], given its [chain] of nodes (itself first, then its ancestors). An element of a web page
 * (any node under an `android.webkit.WebView`, which is how Chrome and app WebViews expose page content) gets a tap
 * gesture at the center of its visible part: Chrome answers `ACTION_CLICK` on a page element from a service like this
 * one with success but dispatches no DOM event (no click, focus or pointer event), so the page never reacts, while a
 * real tap does. Anywhere else the nearest clickable node within eight levels gets `ACTION_CLICK`, and an element
 * without one gets the gesture.
 */
internal fun tapRoute(
    entry: CollectedNode,
    chain: List<AccessibilityNodeInfo>,
    className: (AccessibilityNodeInfo) -> CharSequence? = { it.className },
    isClickable: (AccessibilityNodeInfo) -> Boolean = { it.isClickable },
): TapRoute {
    val gesture = TapRoute.Gesture(entry.element.centerX, entry.element.centerY)
    if (chain.any { className(it)?.toString() == WEB_VIEW_CLASS }) return gesture
    val clickable = chain.take(CLICKABLE_ANCESTOR_DEPTH).firstOrNull(isClickable) ?: return gesture
    return TapRoute.Click(clickable)
}

private const val WEB_VIEW_CLASS = "android.webkit.WebView"
private const val CLICKABLE_ANCESTOR_DEPTH = 8

/**
 * Fills the newest matching verification code through [setText] and marks it consumed only once the fill succeeded:
 * segmented or custom code boxes often reject `ACTION_SET_TEXT`, and the code must stay available for a retry then.
 * Duplicate in-flight retries are already folded by [PhoneControlCallGate].
 */
internal suspend fun fillOtpThenConsume(
    notifications: NotificationBuffer,
    otpId: String?,
    appHint: String?,
    sinceMs: Long,
    setText: suspend (code: String) -> Boolean,
): ActionOutcome {
    val otp = notifications.findLatestOtp(sinceMs = sinceMs, appHint = appHint, otpId = otpId)
        ?: return ActionOutcome.Failed("No unconsumed verification code found in notifications")
    if (!setText(otp.code)) {
        return ActionOutcome.Failed("Failed to fill verification code into target field")
    }
    val _ = notifications.markConsumed(otp.otpId)
    return ActionOutcome.Ok("Filled verification code from ${otp.senderOrTitle} (${otp.packageName})")
}

/** The cached element [ref] names: an exact match first, then one that differs only by the leading "@" or by case. */
internal fun findNodeByRef(nodes: List<CollectedNode>, ref: String): CollectedNode? {
    val trimmed = ref.trim()
    if (trimmed.isEmpty()) return null
    val bare = trimmed.removePrefix("@")
    return nodes.firstOrNull { it.element.ref == trimmed }
        ?: nodes.firstOrNull { it.element.ref.removePrefix("@").equals(bare, ignoreCase = true) }
}

/**
 * The field `input_text` and `fill_verification_code` write into (#29602). A [ref] the caller names is the only
 * candidate: when it does not resolve, or neither it nor an editable descendant can take text, the answer is null and
 * nothing is written, rather than the text (a verification code) going into another field on screen, such as a browser's
 * address bar. Only a call without a ref falls back to the focused editable field, then the first editable one.
 */
internal fun editableTarget(
    nodes: List<CollectedNode>?,
    ref: String?,
    isEditable: (AccessibilityNodeInfo) -> Boolean,
    editableDescendant: (AccessibilityNodeInfo) -> AccessibilityNodeInfo?,
): AccessibilityNodeInfo? {
    if (!ref.isNullOrBlank()) {
        val named = nodes?.let { findNodeByRef(it, ref) }?.node ?: return null
        return if (isEditable(named)) named else editableDescendant(named)
    }
    return nodes?.firstOrNull { it.element.editable && it.element.focused }?.node
        ?: nodes?.firstOrNull { it.element.editable }?.node
}
