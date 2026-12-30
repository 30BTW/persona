package persona.feature.assistant

/**
 * A sidebar row's attention words split by emphasis (U8): [urgent] (needs you) keeps the urgent
 * attention colour, while [deferred] (Can wait) is listed neutrally in ink3 and never joins the urgent count.
 * [combined] is the neutral text for wide rows and accessibility.
 */
internal data class SidebarCountsLabel(
    val urgent: String? = null,
    val deferred: String? = null,
) {
    val combined: String? get() = listOfNotNull(urgent, deferred).takeIf { it.isNotEmpty() }?.joinToString(" · ")
}
