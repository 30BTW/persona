package persona.feature.agents

import android.content.Context
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.designsystem.JSegment
import persona.core.designsystem.JSegmented

/**
 * The legacy [TodosScreen] page's surviving views after the unreachable calendar
 * subtree was removed (#34278, PR-1): list and board. Board is retired in a
 * later slice; the calendar entry is gone.
 */
internal enum class TodosView { List, Board }

/**
 * Persists the surviving list/board choice for the dead legacy shell. It keeps
 * reading the legacy `"todos_calendar"` prefs file / `"view"` key so an existing
 * stored choice and the UI tests' prefs reset keep working; a stale
 * `"calendar"` value falls back to [TodosView.List].
 */
internal class TodoViewPrefs(context: Context) {
    private val prefs = context.applicationContext
        .getSharedPreferences(TodoViewPrefsName, Context.MODE_PRIVATE)

    var view: TodosView
        get() = when (prefs.getString(VIEW_KEY, null)) {
            "board" -> TodosView.Board
            else -> TodosView.List
        }
        set(value) = prefs.edit().putString(VIEW_KEY, if (value == TodosView.Board) "board" else "list").apply()

    private companion object {
        const val TodoViewPrefsName = "todos_calendar"
        const val VIEW_KEY = "view"
    }
}

/** Reactive holder over [TodoViewPrefs]. */
internal class TodoViewState(private val prefs: TodoViewPrefs) {
    var view by mutableStateOf(prefs.view)
        private set

    fun selectView(next: TodosView) {
        view = next
        prefs.view = next
    }
}

@Composable
internal fun rememberTodoViewState(context: Context): TodoViewState =
    remember(context) { TodoViewState(TodoViewPrefs(context)) }

/**
 * Minimal List/Board switch for the legacy shell. The calendar-specific levels,
 * month style, zoom and device-events controls were removed with the calendar
 * subtree. The `todos-view` tag and segment order are preserved for the
 * remaining List/Board tests.
 */
@Composable
internal fun TodoViewBar(
    view: TodosView,
    onView: (TodosView) -> Unit,
    modifier: Modifier = Modifier,
    listControls: (@Composable () -> Unit)? = null,
) {
    Row(modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        JSegmented(
            listOf(
                JSegment(stringResource(R.string.agents_todos_view_list)),
                JSegment(stringResource(R.string.agents_todos_view_board)),
            ),
            selected = view.ordinal,
            onSelect = { onView(TodosView.entries[it]) },
            modifier = Modifier.testTag("todos-view"),
        )
        if (view == TodosView.List) {
            Spacer(Modifier.weight(1f))
            listControls?.invoke()
        }
    }
}
