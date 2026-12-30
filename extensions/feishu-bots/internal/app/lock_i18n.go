package app

import (
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

// Locale-aware wording for the locked-credentials flow. The extension's
// pre-existing page copy is Simplified Chinese; these strings are shipped in
// zh-Hans (base), en and ja per the cross-client localization contract.
const (
	lockBannerMissingTitle = "lock_banner_missing_title"
	lockBannerMissingBody  = "lock_banner_missing_body"
	lockBannerUnavailTitle = "lock_banner_unavailable_title"
	lockBannerUnavailBody  = "lock_banner_unavailable_body"
	lockBannerInvalidTitle = "lock_banner_invalid_title"
	lockBannerInvalidBody  = "lock_banner_invalid_body"
	lockRetryButton        = "lock_retry_button"
	lockRetryFailedToast   = "lock_retry_failed_toast"
	lockRetryMissingToast  = "lock_retry_missing_toast"
	lockRetryInvalidToast  = "lock_retry_invalid_toast"
	lockRetryReadyToast    = "lock_retry_ready_toast"
	lockBotHintMissing     = "lock_bot_hint_missing"
	lockBotHintUnavail     = "lock_bot_hint_unavailable"
	lockBotHintInvalid     = "lock_bot_hint_invalid"
	lockDeleteConfirm      = "lock_delete_confirm"
	lockRegCancelConfirm   = "lock_reg_cancel_confirm"
	lockCalCancelConfirm   = "lock_cal_cancel_confirm"
	lockCalClearConfirm    = "lock_cal_clear_confirm"
	lockRegRestartConfirm  = "lock_reg_restart_confirm"
)

var lockTexts = map[string]map[string]string{
	"zh": {
		lockBannerMissingTitle: "旧机器人还在，但暂时打不开",
		lockBannerMissingBody:  "旧机器人和配置都还在，但打开它们的钥匙不在这次安装里。还需要旧数据的话，先不要重新填写密钥、重新授权或新建机器人，也不要删除保留的数据，否则就不能再接回。不需要旧数据，可以直接重新填写各机器人的密钥继续使用；没有重填的会保持锁定。",
		lockBannerUnavailTitle: "暂时读不到钥匙",
		lockBannerUnavailBody:  "暂时读不到钥匙，可能是网络或服务的问题，旧凭据没有改动。请稍后点“重新检查钥匙”，在这之前不要重新填写密钥。",
		lockBannerInvalidTitle: "钥匙打不开旧凭据",
		lockBannerInvalidBody:  "当前钥匙打不开这些旧凭据，旧凭据原样保留。如果钥匙是你手动填写的，请先核对。也可以重新填写机器人的密钥继续使用，没有重填的会保持锁定。请不要删除卸载时保留的数据。",
		lockRetryButton:        "重新检查钥匙",
		lockRetryFailedToast:   "暂时读不到钥匙，可能是网络或服务问题；请稍后再试，在此之前不要重新填写密钥",
		lockRetryMissingToast:  "没有找到钥匙，旧凭据没有改动。请先接回保留的数据；重新填写后将无法再接回。",
		lockRetryInvalidToast:  "当前钥匙不匹配，旧凭据原样保留；请核对手填钥匙，或重新填写密钥继续使用。",
		lockRetryReadyToast:    "钥匙已就绪",
		lockBotHintMissing:     "该机器人凭据仍锁定。重新填写会新建钥匙，之后无法接回保留数据；要接回请先接回。",
		lockBotHintUnavail:     "暂时读不到钥匙；请稍后点“重新检查钥匙”，在此之前不要重新填写。",
		lockBotHintInvalid:     "钥匙不匹配，旧凭据原样保留；可核对手填钥匙，或重新填写该机器人的密钥继续使用。",
		lockDeleteConfirm:      "该机器人保存的凭据将随机器人一起删除且不能恢复。若你还打算接回保留的数据，请先完成接回再删除。确认删除机器人 {name} 吗？",
		lockRegCancelConfirm:   "该待完成授权中保存的凭据将被删除且不能恢复。若打算接回保留的数据，请先完成接回。确认取消并删除该授权记录吗？",
		lockCalCancelConfirm:   "该待完成日历授权中保存的凭据将被删除且不能恢复。若打算接回保留的数据，请先完成接回。确认取消该日历授权吗？",
		lockCalClearConfirm:    "已保存的日历授权令牌将被清除且不能恢复。若打算接回保留的数据，请先完成接回。确认清除吗？",
		lockRegRestartConfirm:  "继续后，这个机器人的旧凭据会被新的替换。如果还没有接回保留的数据，之后就不能再接回。确认继续？",
	},
	"en": {
		lockBannerMissingTitle: "The old bots are still here, but locked for now",
		lockBannerMissingBody:  "The old bots and their settings are still here, but the key that opens them is not in this installation. If you still need the old data, do not re-enter secrets, re-authorize or create a bot, and do not delete the retained data; otherwise it can no longer be reconnected. If you do not need it, re-enter each bot's secrets to continue. Bots you do not re-enter stay locked.",
		lockBannerUnavailTitle: "Key temporarily unavailable",
		lockBannerUnavailBody:  "The key could not be read, possibly because of a network or service problem; the old credentials were not changed. Tap Re-check key later, and do not re-enter a secret before then.",
		lockBannerInvalidTitle: "The key cannot open the old credentials",
		lockBannerInvalidBody:  "The current key cannot open these old credentials; they were left as-is. If you entered the key by hand, check it first. You can also re-enter a bot's secrets to continue; bots you do not re-enter stay locked. Do not delete the data kept by the uninstall.",
		lockRetryButton:        "Re-check key",
		lockRetryFailedToast:   "The key could not be read, possibly due to a network or service problem; retry later and do not re-enter a secret before then",
		lockRetryMissingToast:  "No key found and the old credentials are unchanged. Reconnect retained data first; re-entering a secret prevents the reconnect afterwards.",
		lockRetryInvalidToast:  "The current key does not match and the old credentials were left as-is; check a hand-entered key or re-enter secrets to continue.",
		lockRetryReadyToast:    "Key ready",
		lockBotHintMissing:     "This bot's credentials are locked. Re-entering a secret creates a new key and prevents reconnecting retained data; reconnect first if needed.",
		lockBotHintUnavail:     "The key is temporarily unreadable; tap Re-check key later and do not re-enter a secret before then.",
		lockBotHintInvalid:     "The key does not match and the old credentials were kept as-is; check a hand-entered key or re-enter this bot's secrets to continue.",
		lockDeleteConfirm:      "The credentials saved for this bot will be deleted together with the bot and cannot be recovered. If you plan to reconnect the retained data, reconnect it before deleting. Delete bot {name}?",
		lockRegCancelConfirm:   "The credentials saved in this pending authorization will be deleted and cannot be recovered. If you plan to reconnect the retained data, reconnect it first. Cancel and delete this authorization record?",
		lockCalCancelConfirm:   "The credentials saved in this pending calendar authorization will be deleted and cannot be recovered. If you plan to reconnect the retained data, reconnect it first. Cancel this calendar authorization?",
		lockCalClearConfirm:    "The saved calendar authorization tokens will be cleared and cannot be recovered. If you plan to reconnect the retained data, reconnect it first. Clear them?",
		lockRegRestartConfirm:  "Continuing replaces this bot's old credentials with new ones. If you have not reconnected the retained data yet, it can no longer be reconnected afterwards. Continue?",
	},
	"ja": {
		lockBannerMissingTitle: "古いボットは残っていますが、現在は開けません",
		lockBannerMissingBody:  "以前のボットと設定は残っていますが、それらを開くキーがこのインストールにありません。以前のデータが必要な場合は、認証情報の再入力、再認証、ボットの新規作成、保持データの削除を行わないでください。行うと、保持データを接続し直せなくなります。不要な場合は、各ボットの認証情報を再入力すれば続けて使えます。再入力しないボットはロックされたままです。",
		lockBannerUnavailTitle: "キーを一時的に読み取れません",
		lockBannerUnavailBody:  "キーを読み取れませんでした。ネットワークまたはサービスの問題の可能性があり、古い認証情報は変更されていません。後で「キーを再確認」を押し、それまで認証情報を再入力しないでください。",
		lockBannerInvalidTitle: "キーで古い認証情報を開けません",
		lockBannerInvalidBody:  "現在のキーではこれらの古い認証情報を開けません。認証情報はそのまま残っています。手動で入力したキーの場合は先に確認してください。ボットの認証情報を再入力して続けることもでき、再入力しないものはロックされたままです。アンインストール時に保持したデータは削除しないでください。",
		lockRetryButton:        "キーを再確認",
		lockRetryFailedToast:   "キーを読み取れない可能性があります（ネットワークまたはサービスの問題）。後で再試行し、それまで再入力しないでください",
		lockRetryMissingToast:  "キーが見つからず、古い認証情報は変更されていません。先に保持データを接続し直してください。再入力後は接続し直せません。",
		lockRetryInvalidToast:  "現在のキーは一致せず、古い認証情報はそのまま残っています。手動入力のキーを確認するか、認証情報を再入力して続けてください。",
		lockRetryReadyToast:    "キーを準備しました",
		lockBotHintMissing:     "このボットの認証情報はロックされています。再入力すると新しいキーが作成され、保持データを接続し直せなくなります。必要なら先に接続してください。",
		lockBotHintUnavail:     "キーを一時的に読み取れません。後で「キーを再確認」を押し、それまで再入力しないでください。",
		lockBotHintInvalid:     "キーが一致せず古い認証情報はそのまま残っています。手動入力のキーを確認するか、このボットの認証情報を再入力して続けてください。",
		lockDeleteConfirm:      "このボットに保存された認証情報はボットごと削除され、復元できません。保持データを接続し直す予定がある場合は、削除前に接続してください。ボット「{name}」を削除しますか？",
		lockRegCancelConfirm:   "この未完了の認証に保存された認証情報は削除され、復元できません。保持データを接続し直す予定がある場合は先に接続してください。認証を取消して削除しますか？",
		lockCalCancelConfirm:   "この未完了のカレンダー認証に保存された認証情報は削除され、復元できません。保持データを接続し直す予定がある場合は先に接続してください。カレンダー認証を取消しますか？",
		lockCalClearConfirm:    "保存済みのカレンダー認証トークンは削除され、復元できません。保持データを接続し直す予定がある場合は先に接続してください。クリアしますか？",
		lockRegRestartConfirm:  "続行すると、このボットの以前の認証情報は新しいものに置き換わります。保持データをまだ接続し直していない場合、以後は接続し直せなくなります。続行しますか？",
	},
}

// normalizeLockLocale maps a BCP 47 locale to the supported lock-flow languages.
func normalizeLockLocale(raw string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "zh"):
		return "zh"
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "ja"):
		return "ja"
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "en"):
		return "en"
	default:
		return "zh"
	}
}

// uiLocale resolves the language of one UI request; extension UI context keeps
// the request's BCP 47 tag (docs/protocol/i18n.md).
func uiLocale(r *ext.UIRequest) string {
	if r != nil {
		return normalizeLockLocale(r.Locale)
	}
	return "zh"
}

// lockText returns the localized locked-flow text for the request language,
// falling back to Simplified Chinese.
func lockText(locale, key string, args ...string) string {
	if m, ok := lockTexts[locale]; ok {
		if text, ok := m[key]; ok {
			return formatLockText(text, args)
		}
	}
	return formatLockText(lockTexts["zh"][key], args)
}

// lockAwareConfirm keeps the existing confirmation text when credentials are
// open and switches to the locked-ciphertext warning for locked records.
func lockAwareConfirm(locale string, locked bool, normal, lockedKey string, args ...string) string {
	if !locked {
		return normal
	}
	return lockText(locale, lockedKey, args...)
}

// botLockedHint picks the detail hint matching the current lock reason.
func botLockedHint(locale, notice string) string {
	switch notice {
	case keyNoticeUnavailable:
		return lockText(locale, lockBotHintUnavail)
	case keyNoticeInvalid:
		return lockText(locale, lockBotHintInvalid)
	default:
		return lockText(locale, lockBotHintMissing)
	}
}

// formatLockText substitutes the {name} placeholder (first argument).
func formatLockText(text string, args []string) string {
	if len(args) > 0 {
		text = strings.ReplaceAll(text, "{name}", args[0])
	}
	return text
}
