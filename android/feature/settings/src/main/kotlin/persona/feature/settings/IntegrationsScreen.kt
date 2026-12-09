package persona.feature.settings

import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.navigation3.runtime.NavKey
import kotlinx.coroutines.launch
import persona.core.contracts.api.ChannelManagement
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.SUBSCRIPTIONS_UI
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JChannelMark
import persona.core.designsystem.JChip
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JStateLabel
import persona.core.designsystem.LocalLarkFeatures
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.MailAccess
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding
import persona.core.navigation.ChannelRoute
import persona.core.navigation.ConnectorRoute
import persona.core.navigation.ExtensionCatalogRoute
import persona.core.navigation.ExtensionMarketRoute
import persona.core.navigation.ExtensionRoute
import persona.core.navigation.ExtensionUiRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute

/**
 * Settings › Integrations & Extensions (#18024 / #14802):
 * unifies chat channels, built-in & hub connectors, inbox sources, installed extensions, UI slots,
 * and the extension market behind one attention-driven overview while drilling directly into
 * Android's existing detail screens.
 */
@Composable
internal fun IntegrationsPage(
    services: SettingsServices,
    mine: SettingsServices,
    assistant: CurrentAssistant,
    owner: String?,
    channelService: ChannelManagement?,
    mailAccess: MailAccess,
    channelsAvailable: Boolean,
    extensionsAvailable: Boolean,
    inboxSources: Boolean,
    phonePermissionsOn: Int,
    connection: ConnectionState,
    slots: ExtensionSlots?,
    slotsState: ExtensionSlotsState,
    slotCards: List<ExtensionCardSlot>,
    detailKey: NavKey?,
    onBack: () -> Unit,
    onOpenDestination: (IntegrationDestination) -> Unit,
    onNavigate: ((NavKey) -> Unit)?,
    onOpenPage: (SettingsPage) -> Unit,
    onOpenExternalSources: (() -> Unit)? = null,
) {
    val res = LocalResources.current
    val scope = rememberCoroutineScope()
    val larkChats = LocalLarkFeatures.current.chats
    val connectorsService = mine.connectors.takeUnless { services.demo }
    val extensionService = mine.extensions.takeUnless { services.demo }
    val assistantRepo = services.assistant.takeUnless { services.demo }
    val model = remember(channelService, extensionService, connectorsService, assistantRepo, assistant.id) {
        IntegrationsListModel(channelService, extensionService, connectorsService, assistantRepo)
    }
    val state by model.state.collectAsState()
    var filterName by rememberSaveable { mutableStateOf(IntegrationFilter.All.name) }
    val activeFilter = IntegrationFilter.entries.firstOrNull { it.name == filterName } ?: IntegrationFilter.All

    val loadAll: (Boolean) -> Unit = { refreshAssistant ->
        if (!services.demo) {
            scope.launch {
                model.load(
                    channelsAvailable = channelsAvailable,
                    extensionsAvailable = extensionsAvailable,
                    mailAccess = mailAccess,
                    larkChats = larkChats,
                    refreshAssistant = refreshAssistant,
                )
            }
            if (slots != null && connection == ConnectionState.Online) {
                scope.launch { slots.load() }
            }
        }
    }

    LaunchedEffect(model, services.demo, channelsAvailable, extensionsAvailable, mailAccess, larkChats, connection) {
        if (!services.demo && connection == ConnectionState.Online) {
            model.load(channelsAvailable, extensionsAvailable, mailAccess, larkChats, refreshAssistant = false)
        }
    }
    LaunchedEffect(extensionService, model) {
        if (extensionService != null) {
            ExtensionChanges.of(extensionService).collect {
                model.load(channelsAvailable, extensionsAvailable, mailAccess, larkChats, refreshAssistant = false)
            }
        }
    }

    val logoApi = extensionService?.let { rememberPinned(it, listOf(listOf("extensions"), listOf("plugins")), assistant.id) }
    val logoLoader = rememberExtensionLogoLoader(logoApi)
    val subscriptionCounts = rememberSubscriptionCounts(extensionService.takeIf { inboxSources }) { true }
    val failingSubscriptions = subscriptionCounts?.second ?: 0

    val catalog = remember(
        res,
        state.channels,
        state.extensions,
        state.connectors,
        state.mailAccounts,
        state.larkStatus,
        mailAccess,
        larkChats,
        phonePermissionsOn,
        assistant,
        owner,
        services.demo,
    ) {
        buildIntegrationCatalog(
            res = res,
            input = IntegrationCatalogInput(
                channels = if (services.demo) emptyList() else state.channels,
                extensions = if (services.demo) emptyList() else state.extensions,
                connectors = if (services.demo) emptyList() else state.connectors,
                mailAccounts = if (services.demo) null else state.mailAccounts,
                larkStatus = if (services.demo) null else state.larkStatus,
                mailAccess = if (services.demo) MailAccess.StoredOnly else mailAccess,
                larkChats = if (services.demo) false else larkChats,
                phonePermissionsOn = phonePermissionsOn,
                assistant = assistant,
                owner = owner,
                includePhone = true,
            ),
        )
    }

    val totalAttention = catalog.attentionCount + if (inboxSources && failingSubscriptions > 0) 1 else 0
    val effectiveFilter = if (activeFilter == IntegrationFilter.Attention && totalAttention == 0) {
        IntegrationFilter.All
    } else activeFilter
    LaunchedEffect(totalAttention, activeFilter) {
        if (activeFilter == IntegrationFilter.Attention && totalAttention == 0) {
            filterName = IntegrationFilter.All.name
        }
    }

    val sections = remember(catalog, effectiveFilter) { catalog.sections(effectiveFilter) }
    val showInboxShortcut = !services.demo && inboxSources && onNavigate != null && (
        effectiveFilter == IntegrationFilter.All ||
            effectiveFilter == IntegrationFilter.Data ||
            (effectiveFilter == IntegrationFilter.Attention && failingSubscriptions > 0)
        )
    val showMarketShortcut = !services.demo && state.marketsAvailable && onNavigate != null
    val showSlots = !services.demo && onNavigate != null &&
        (assistant.roster == null || assistant.id == assistant.roster?.defaultManagerId) &&
        (effectiveFilter == IntegrationFilter.All || effectiveFilter == IntegrationFilter.Tools)
    val showExternalSourcesRow = onOpenExternalSources != null && !services.demo &&
        (effectiveFilter == IntegrationFilter.All || effectiveFilter == IntegrationFilter.Data)
    val showSentRow = services.sent != null && !services.demo &&
        (effectiveFilter == IntegrationFilter.All || effectiveFilter == IntegrationFilter.Data)
    val inboxSourcesTitle = stringResource(R.string.settings_inbox_sources)
    val roster = LocalManagerRoster.current

    JListPage(
        title = stringResource(R.string.settings_home_integrations),
        onBack = onBack,
        refreshing = state.loading && state.loadedOnce,
        onRefresh = { loadAll(true) },
    ) {
        if (services.demo) {
            item("integrations-demo") {
                JNotice(stringResource(R.string.settings_integrations_demo_notice))
            }
        }
        if (state.partialError) {
            item("integrations-partial-error") {
                JNotice(
                    stringResource(R.string.settings_integrations_partial_error),
                    Modifier.padding(top = Tokens.Space.m),
                    status = Status.NeedsYou,
                    actionLabel = stringResource(R.string.settings_src_retry),
                    onAction = { loadAll(false) },
                )
            }
        }
        item("integrations-intro") {
            SettingsCaption(
                stringResource(R.string.settings_integrations_intro),
                Modifier.padding(horizontal = rowPadding, vertical = Tokens.Space.s),
            )
        }
        integrationsQuickShortcuts(
            showInboxSources = showInboxShortcut,
            inboxSourcesTitle = inboxSourcesTitle,
            subscriptionCounts = subscriptionCounts,
            showMarket = showMarketShortcut,
            detailKey = detailKey,
            onOpenInboxSources = {
                onNavigate?.invoke(ExtensionUiRoute(SUBSCRIPTIONS_UI, "pages", inboxSourcesTitle))
            },
            onOpenMarket = { onNavigate?.invoke(ExtensionMarketRoute) },
        )
        if (showSlots) {
            extensionSlotItems(
                state = slotsState,
                cards = slotCards,
                selected = { place ->
                    detailKey == ExtensionUiRoute(place.extension, place.id, place.title.ifBlank { place.id })
                },
                onOpen = { place ->
                    onNavigate?.invoke(ExtensionUiRoute(place.extension, place.id, place.title.ifBlank { place.id }))
                },
            )
        }
        item("integrations-filters") {
            IntegrationsFilterBar(
                selected = effectiveFilter,
                catalog = catalog,
                attentionCount = totalAttention,
                onSelect = { filterName = it.name },
            )
        }
        if (!services.demo && state.loading && !state.loadedOnce) {
            item("integrations-loading") { JLoading() }
        }
        if (sections.isEmpty() && (!state.loading || state.loadedOnce || services.demo)) {
            item("integrations-empty") {
                val filtered = effectiveFilter != IntegrationFilter.All
                JEmptyState(
                    title = stringResource(
                        if (filtered) R.string.settings_integrations_empty_filtered_title
                        else R.string.settings_integrations_empty_all_title,
                    ),
                    description = stringResource(
                        if (filtered) R.string.settings_integrations_empty_filtered_detail
                        else R.string.settings_integrations_empty_all_detail,
                    ),
                    icon = PersonaIcons.skills,
                    action = if (filtered) {
                        {
                            JButton(
                                stringResource(R.string.settings_integrations_show_all),
                                onClick = { filterName = IntegrationFilter.All.name },
                                kind = JButtonKind.Secondary,
                                size = JButtonSize.Small,
                            )
                        }
                    } else null,
                )
            }
        }
        sections.forEach { section ->
            item("section-${section.group.name}") {
                JSectionHeader(
                    stringResource(section.group.titleRes()),
                    count = section.items.size.takeIf { section.items.size > 1 },
                )
            }
            itemsIndexed(section.items, key = { _, item -> item.key }) { index, item ->
                JGroupItem(GroupPosition.of(index, section.items.size)) {
                    IntegrationCatalogRow(
                        item = item,
                        selected = isIntegrationItemSelected(item, detailKey, roster),
                        logoApi = logoApi,
                        logoLoader = logoLoader,
                        onClick = item.destination?.let { dest -> { onOpenDestination(dest) } },
                    )
                }
            }
        }
        if (showExternalSourcesRow || showSentRow) {
            val footerCount = (if (showExternalSourcesRow) 1 else 0) + (if (showSentRow) 1 else 0)
            var footerIndex = 0
            if (showExternalSourcesRow) {
                val pos = GroupPosition.of(footerIndex++, footerCount)
                item("integrations-external-sources") {
                    JGroupItem(pos, Modifier.padding(top = Tokens.Space.l)) {
                        JRow(
                            title = stringResource(R.string.settings_ext_src_section),
                            leadingIcon = PersonaIcons.link,
                            subtitle = stringResource(R.string.settings_ext_src_subtitle),
                            onClick = onOpenExternalSources,
                        )
                    }
                }
            }
            if (showSentRow) {
                val pos = GroupPosition.of(footerIndex, footerCount)
                val topPad = if (showExternalSourcesRow) Modifier else Modifier.padding(top = Tokens.Space.l)
                item("integrations-sent") {
                    JGroupItem(pos, topPad) {
                        JRow(
                            selected = detailKey == SettingsPageRoute(SettingsPage.Sent),
                            title = stringResource(R.string.settings_sent_title),
                            leadingIcon = PersonaIcons.sentAsYou,
                            subtitle = stringResource(R.string.settings_sent_subtitle),
                            onClick = { onOpenPage(SettingsPage.Sent) },
                        )
                    }
                }
            }
        }
    }
}

private fun IntegrationGroup.titleRes(): Int = when (this) {
    IntegrationGroup.Attention -> R.string.settings_integrations_group_attention
    IntegrationGroup.InUse -> R.string.settings_integrations_group_in_use
    IntegrationGroup.Available -> R.string.settings_integrations_group_available
}

private fun LazyListScope.integrationsQuickShortcuts(
    showInboxSources: Boolean,
    inboxSourcesTitle: String,
    subscriptionCounts: Pair<Int, Int>?,
    showMarket: Boolean,
    detailKey: NavKey?,
    onOpenInboxSources: () -> Unit,
    onOpenMarket: () -> Unit,
) {
    val entries = buildList {
        if (showInboxSources) add("inbox-sources")
        if (showMarket) add("market")
    }
    if (entries.isEmpty()) return
    entries.forEachIndexed { index, kind ->
        val position = GroupPosition.of(index, entries.size)
        val topPadding = if (index == 0) Modifier.padding(top = Tokens.Space.s) else Modifier
        if (kind == "inbox-sources") {
            item("integrations-shortcut-sources") {
                val failing = subscriptionCounts?.second ?: 0
                val active = subscriptionCounts?.first ?: 0
                val subtitle = when {
                    failing > 0 -> stringResource(R.string.settings_subscriptions_counts_failing, active, failing)
                    active > 0 -> stringResource(R.string.settings_subscriptions_counts_on, active)
                    else -> stringResource(R.string.settings_inbox_sources_detail)
                }
                JGroupItem(position, topPadding) {
                    JRow(
                        title = inboxSourcesTitle,
                        subtitle = subtitle,
                        leadingIcon = PersonaIcons.inProgress,
                        trailing = if (failing > 0) {
                            {
                                JStateLabel(
                                    stringResource(R.string.settings_integrations_filter_attention),
                                    Status.NeedsYou,
                                    problem = true,
                                )
                            }
                        } else null,
                        chevron = true,
                        selected = (detailKey as? ExtensionUiRoute)?.extensionId == SUBSCRIPTIONS_UI,
                        onClick = onOpenInboxSources,
                    )
                }
            }
        } else {
            item("integrations-shortcut-market") {
                JGroupItem(position, topPadding) {
                    JRow(
                        title = stringResource(R.string.settings_ext_market),
                        subtitle = stringResource(R.string.settings_ext_market_subtitle),
                        leadingIcon = PersonaIcons.skills,
                        selected = detailKey == ExtensionMarketRoute,
                        onClick = onOpenMarket,
                    )
                }
            }
        }
    }
}

@Composable
private fun IntegrationsFilterBar(
    selected: IntegrationFilter,
    catalog: IntegrationCatalogSnapshot,
    attentionCount: Int,
    onSelect: (IntegrationFilter) -> Unit,
) {
    val scroll = rememberScrollState()
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .horizontalScroll(scroll)
            .padding(vertical = Tokens.Space.m)
            .testTag("integrations-filter-bar"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JChip(
            text = stringResource(R.string.settings_integrations_filter_all),
            selected = selected == IntegrationFilter.All,
            count = catalog.count(IntegrationFilter.All).takeIf { it > 0 },
            onClick = { onSelect(IntegrationFilter.All) },
        )
        if (attentionCount > 0) {
            JChip(
                text = stringResource(R.string.settings_integrations_filter_attention),
                selected = selected == IntegrationFilter.Attention,
                status = Status.NeedsYou,
                count = attentionCount,
                onClick = { onSelect(IntegrationFilter.Attention) },
            )
        }
        JChip(
            text = stringResource(R.string.settings_integrations_filter_channels),
            selected = selected == IntegrationFilter.Channels,
            count = catalog.count(IntegrationFilter.Channels).takeIf { it > 0 },
            onClick = { onSelect(IntegrationFilter.Channels) },
        )
        JChip(
            text = stringResource(R.string.settings_integrations_filter_data),
            selected = selected == IntegrationFilter.Data,
            count = catalog.count(IntegrationFilter.Data).takeIf { it > 0 },
            onClick = { onSelect(IntegrationFilter.Data) },
        )
        JChip(
            text = stringResource(R.string.settings_integrations_filter_tools),
            selected = selected == IntegrationFilter.Tools,
            count = catalog.count(IntegrationFilter.Tools).takeIf { it > 0 },
            onClick = { onSelect(IntegrationFilter.Tools) },
        )
    }
}

@Composable
private fun IntegrationCatalogRow(
    item: IntegrationCatalogEntry,
    selected: Boolean,
    logoApi: ExtensionManagement?,
    logoLoader: coil3.ImageLoader?,
    onClick: (() -> Unit)?,
) {
    val trailing: @Composable () -> Unit = {
        JStateLabel(item.statusText, item.dotStatus, problem = item.isProblem)
    }
    when (val visual = item.visual) {
        is IntegrationVisual.Channel -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leading = { JChannelMark(visual.channel) },
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
        is IntegrationVisual.Extension -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leading = { ExtensionLogo(visual.iconUrl, logoApi, logoLoader) },
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
        IntegrationVisual.Phone -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leadingIcon = PersonaIcons.thisDevice,
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
        IntegrationVisual.Mail -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leadingIcon = PersonaIcons.mail,
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
        IntegrationVisual.Lark -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leadingIcon = PersonaIcons.message,
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
        IntegrationVisual.Connector -> JRow(
            title = item.title,
            subtitle = item.subtitle,
            leadingIcon = PersonaIcons.plugins,
            trailing = trailing,
            chevron = onClick != null,
            selected = selected,
            onClick = onClick,
        )
    }
}

internal fun isIntegrationItemSelected(
    item: IntegrationCatalogEntry,
    detailKey: NavKey?,
    roster: persona.core.contracts.api.ManagerRoster?,
): Boolean = when (val dest = item.destination) {
    is IntegrationDestination.Channel -> detailKey == ChannelRoute(dest.channelId)
    is IntegrationDestination.MarketExtension ->
        detailKey is ExtensionCatalogRoute && detailKey.marketId == dest.marketId && detailKey.extensionId == dest.extensionId
    is IntegrationDestination.Extension ->
        detailKey is ExtensionRoute && detailKey.extensionId == dest.extensionId &&
            roster.ownerOrDefault(detailKey.manager) == roster.ownerOrDefault(dest.manager)
    is IntegrationDestination.Connector ->
        detailKey is ConnectorRoute && detailKey.connectorId == dest.connectorId &&
            roster.ownerOrDefault(detailKey.manager) == roster.ownerOrDefault(dest.manager)
    is IntegrationDestination.Page -> detailKey == SettingsPageRoute(dest.page)
    null -> false
}
