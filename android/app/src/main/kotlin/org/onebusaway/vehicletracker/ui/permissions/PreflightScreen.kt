package org.onebusaway.vehicletracker.ui.permissions

import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.ContentTransform
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.AnimationVector1D
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import org.onebusaway.vehicletracker.R
import org.onebusaway.vehicletracker.ui.components.SetupBackButton
import org.onebusaway.vehicletracker.ui.isolated
import org.onebusaway.vehicletracker.ui.theme.AppMotion
import org.onebusaway.vehicletracker.ui.theme.AppTheme
import org.onebusaway.vehicletracker.ui.theme.fadeThroughIn
import org.onebusaway.vehicletracker.ui.theme.fadeThroughOut

internal val MarkerSize = 44.dp
private val AllowedShape = RoundedCornerShape(14.dp)

/** A row's icon, title and why, as the checklist shows them before anything is answered. */
internal class RowText(@DrawableRes val icon: Int, @StringRes val title: Int, @StringRes val why: Int)

internal fun textOf(row: PermissionRow): RowText = when (row) {
    PermissionRow.LOCATION -> RowText(R.drawable.ic_location_on, R.string.preflight_location, R.string.preflight_location_why)
    PermissionRow.PRECISE -> RowText(R.drawable.ic_my_location, R.string.preflight_precise, R.string.preflight_precise_why)
    PermissionRow.BACKGROUND -> RowText(R.drawable.ic_schedule_outline, R.string.preflight_background, R.string.preflight_background_why)
    PermissionRow.NOTIFICATIONS -> RowText(R.drawable.ic_notifications, R.string.preflight_notifications, R.string.preflight_notifications_why)
    PermissionRow.BATTERY -> RowText(R.drawable.ic_battery_saver, R.string.preflight_battery, R.string.preflight_battery_why)
    PermissionRow.LOCATION_SERVICES ->
        RowText(R.drawable.ic_location_searching, R.string.preflight_location_services, R.string.preflight_location_services_why)
}

/**
 * The checklist [flow] shows before reporting starts, for [vehicleId], over the screen that asked for it, with the
 * location notice over the checklist before Android asks for location. The screen keeps it out of TalkBack's reach
 * while it is up, and Back on it is [PermissionFlowController.cancel].
 */
@Composable
internal fun PreflightOverlay(flow: PermissionFlowController, notice: LocationNoticeState, vehicleId: String) {
    AnimatedVisibility(visible = flow.visible, enter = fadeThroughIn(), exit = fadeThroughOut()) {
        LocationNoticeHost(
            visible = flow.showsNotice(notice.agreed),
            server = notice.server,
            onAgree = notice.agree,
            onNotNow = flow::declineNotice,
        ) {
            PreflightContent(
                vehicleId = vehicleId,
                rows = flow.checklist,
                canContinue = flow.canContinue,
                onBack = flow::cancel,
                onContinue = flow::onContinue,
                onRowAction = flow::onRowAction,
            )
        }
    }
}

/**
 * Everything the app needs to report [vehicleId], each with why, before Android asks for any of it. Continue walks
 * Android's prompts in turn while this stays on screen under them, and each answer changes only its own row. A row that
 * stops the trip offers the one thing that fixes it.
 */
@Composable
internal fun PreflightContent(
    vehicleId: String,
    rows: List<ChecklistRow>,
    canContinue: Boolean,
    onBack: () -> Unit,
    onContinue: () -> Unit,
    onRowAction: () -> Unit,
) {
    // Over the run board, which it hides until the run starts or the driver goes back.
    Surface(Modifier.fillMaxSize()) {
        Column {
            Row(Modifier.fillMaxWidth().height(56.dp).padding(start = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                SetupBackButton(onBack)
            }
            Column(Modifier.weight(1f).verticalScroll(rememberScrollState())) {
                Text(
                    text = stringResource(R.string.preflight_title),
                    style = MaterialTheme.typography.headlineLarge,
                    modifier = Modifier.padding(start = 24.dp, top = 8.dp, end = 24.dp).semantics { heading() },
                )
                Text(
                    text = stringResource(R.string.preflight_message, isolated(vehicleId)),
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(start = 24.dp, top = 8.dp, end = 24.dp, bottom = 20.dp),
                )
                rows.forEach { row ->
                    key(row.row) { PreflightRow(row, onRowAction) }
                }
            }
            Button(
                onClick = onContinue,
                enabled = canContinue,
                modifier = Modifier.fillMaxWidth().padding(24.dp).height(56.dp),
            ) {
                Text(stringResource(R.string.preflight_continue), style = MaterialTheme.typography.titleMedium)
            }
        }
    }
}

/**
 * One thing the app needs. When its answer comes in, its marker and state change in place, with a quick fade. When the
 * screen sees it become allowed, the row ticks instead: the icon turns into a check and the row settles.
 */
@Composable
private fun PreflightRow(row: ChecklistRow, onAction: () -> Unit) {
    val text = textOf(row.row)
    val tick = rememberRowTick(allowed = row.state == RowState.ALLOWED)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = 76.dp)
            .graphicsLayer { translationY = tick.dip.toPx() }
            .padding(horizontal = 24.dp, vertical = 8.dp),
        horizontalArrangement = Arrangement.spacedBy(16.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Row(
            modifier = Modifier.weight(1f).semantics(mergeDescendants = true) {},
            horizontalArrangement = Arrangement.spacedBy(16.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            AnimatedContent(row.state.marker, transitionSpec = { tick.markerChange() }, label = "marker") {
                Marker(it, text.icon)
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(stringResource(text.title), style = MaterialTheme.typography.titleMedium)
                Text(
                    text = stringResource(whyOf(row.state) ?: text.why),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        val label = labelOf(row.state)
        val said = label?.let { stringResource(R.string.preflight_row_state, stringResource(text.title), stringResource(it)) }
        AnimatedContent(
            targetState = row.state,
            // The words fade from one state to the next, but one node says the state, with the row's name, so TalkBack
            // reads a change once. They take their new width at once: a width that grew frame by frame would wrap the
            // row's reason again on every frame.
            modifier = if (actionOf(row.state) == null) {
                Modifier.clearAndSetSemantics {
                    said?.let { contentDescription = it }
                    liveRegion = LiveRegionMode.Polite
                }
            } else {
                Modifier.semantics {}
            },
            transitionSpec = { crossFade() using null },
            label = "state",
        ) { state ->
            RowEnd(state, onAction)
        }
    }
}

/** A row's tick, as the screen sees it become allowed: [ticks] for the marker, [dip] how far the row is pushed down. */
@Stable
internal class RowTick(val ticks: Boolean, private val settling: Animatable<Float, AnimationVector1D>) {
    val dip: Dp get() = settling.value.dp

    fun markerChange(): ContentTransform = if (ticks) tick() else crossFade()
}

@Composable
internal fun rememberRowTick(allowed: Boolean): RowTick {
    // Once a row has shown allowed, it never ticks: asking Android again for precise location takes the location row
    // back to Next, and the same grant would tick twice.
    var shownAllowed by remember { mutableStateOf(allowed) }
    val ticks = remember(allowed) { allowed && !shownAllowed }
    val dip = remember { Animatable(0f) }
    LaunchedEffect(ticks) {
        if (!ticks) return@LaunchedEffect
        shownAllowed = true
        dip.settleAfterTick()
    }
    return RowTick(ticks, dip)
}

/**
 * Pushes the row down as it ticks and springs it back. A row that stops being allowed mid-spring cancels this, and is
 * put back in place rather than left part way down: it never ticks again to finish the spring.
 */
internal suspend fun Animatable<Float, AnimationVector1D>.settleAfterTick() {
    try {
        animateTo(0f, AppMotion.defaultSpatialSpec(), initialVelocity = SETTLE_PUSH)
    } finally {
        snapTo(0f)
    }
}

/** How fast the row is pushed down as it ticks: with [AppMotion.defaultSpatialSpec], about 2 dp at most, and back. */
private const val SETTLE_PUSH = 134f

/** The check grows in on the spring for something small landing, while the icon shrinks away. */
private fun tick(): ContentTransform {
    val checkIn = fadeIn(AppMotion.defaultEffectsSpec()) + scaleIn(AppMotion.expressiveFastSpatialSpec(), initialScale = 0.5f)
    val iconOut = fadeOut(AppMotion.fastEffectsSpec()) + scaleOut(AppMotion.defaultSpatialSpec(), targetScale = 0.6f)
    // No size change to animate, and a clip would cut the check as it settles a little past its size and back.
    return ContentTransform(checkIn, iconOut, sizeTransform = null)
}

internal fun crossFade() = fadeIn(AppMotion.defaultEffectsSpec()) togetherWith fadeOut(AppMotion.defaultEffectsSpec())

/** What a row says in place of its why once answered, or null to keep it. */
@StringRes
private fun whyOf(state: RowState): Int? = when (state) {
    RowState.SKIPPED -> R.string.preflight_skipped_why
    RowState.NEEDED, RowState.NEEDED_IN_SETTINGS -> R.string.preflight_location_needed
    RowState.APPROXIMATE -> R.string.preflight_approximate
    else -> null
}

/** The action that unblocks a row, or null when the driver has nothing to do there. */
@StringRes
private fun actionOf(state: RowState): Int? = when (state) {
    RowState.NEEDED, RowState.APPROXIMATE, RowState.OFF -> R.string.preflight_try_again
    RowState.NEEDED_IN_SETTINGS -> R.string.preflight_open_settings
    else -> null
}

/** A row's state in words, or null for a row not reached yet or one with an action. */
@StringRes
private fun labelOf(state: RowState): Int? = when (state) {
    RowState.ALLOWED -> R.string.preflight_allowed
    RowState.SKIPPED -> R.string.preflight_skipped
    RowState.NEXT -> R.string.preflight_next
    else -> null
}

/** The state in words at the end of the row, or the action that unblocks it. */
@Composable
private fun RowEnd(state: RowState, onAction: () -> Unit) {
    val action = actionOf(state)
    if (action != null) {
        TextButton(onClick = onAction) { Text(stringResource(action)) }
        return
    }
    val label = labelOf(state) ?: return
    Text(
        text = stringResource(label),
        style = MaterialTheme.typography.labelLarge,
        color = if (state == RowState.NEXT) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

/** How a row's marker looks; the states that wait on the driver keep the look of the row Android is on. */
internal enum class Marker { DONE, SKIPPED, CURRENT, PENDING }

private val RowState.marker: Marker
    get() = when (this) {
        RowState.ALLOWED -> Marker.DONE
        RowState.SKIPPED -> Marker.SKIPPED
        RowState.NOT_REACHED -> Marker.PENDING
        RowState.NEXT, RowState.NEEDED, RowState.NEEDED_IN_SETTINGS, RowState.APPROXIMATE, RowState.OFF -> Marker.CURRENT
    }

@Composable
internal fun Marker(marker: Marker, @DrawableRes icon: Int) {
    val colors = MaterialTheme.colorScheme
    val look = when (marker) {
        Marker.DONE -> Modifier.background(colors.primary, AllowedShape)
        // Filled, as the pending ring is, to stand on Permission check's line.
        Marker.SKIPPED -> Modifier.background(colors.surface, CircleShape).border(2.dp, AppTheme.problemColors.iconOnSurface, CircleShape)
        Marker.CURRENT -> Modifier.background(colors.primaryContainer, CircleShape)
        Marker.PENDING -> Modifier.background(colors.surface, CircleShape).dashedRing(colors.outlineVariant)
    }
    val (glyph, tint) = when (marker) {
        Marker.DONE -> R.drawable.ic_check to colors.onPrimary
        Marker.SKIPPED -> R.drawable.ic_remove to AppTheme.problemColors.iconOnSurface
        Marker.CURRENT -> icon to colors.onPrimaryContainer
        Marker.PENDING -> icon to colors.onSurfaceVariant
    }
    Box(Modifier.size(MarkerSize).then(look), contentAlignment = Alignment.Center) {
        // The state is said in words at the end of the row.
        Icon(painterResource(glyph), contentDescription = null, tint = tint, modifier = Modifier.size(22.dp))
    }
}

private fun Modifier.dashedRing(color: Color) = drawBehind {
    val stroke = 2.dp.toPx()
    drawCircle(
        color = color,
        radius = (size.minDimension - stroke) / 2,
        center = Offset(size.width / 2, size.height / 2),
        style = Stroke(width = stroke, pathEffect = PathEffect.dashPathEffect(floatArrayOf(4.dp.toPx(), 4.dp.toPx()))),
    )
}
