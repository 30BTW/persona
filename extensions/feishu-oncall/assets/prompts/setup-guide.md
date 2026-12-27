# Feishu On-Call setup

Run feishuoncall_health. Use the returned setup_guide_path and fix missing settings one at a time. Register a bot with the public Feishu Open Platform, enable long connections for message receipt, bot joins and card actions, and authorize only the required chats. Configure the bot profile locally with lark-cli. Never paste credentials into chat, arguments or logs. Use a protected input prompt such as read -rs for interactive entry and clear the value afterwards.

Set app_id and lark_profile. Keep mention_watcher_enabled=false unless an operator has configured an authorized local message archive. Limit allowed_chat_ids to a test group. Confirm group membership before feishuoncall_policy_update. For owner recognition, use owner_union_id from an authorized /open-apis/authen/v1/user_info response or bot_owner_open_id from the bot's own app. Verify is_owner with a test message.

Only configure audited read-only adapters. Test a synthetic alert with automatic replies disabled. Check setup_status=ready and the individual event channels before enabling real traffic. A visible executable does not prove data access.
