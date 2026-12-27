package main

import "strings"

type uiTexts struct {
	title                      string
	all                        string
	lists                      string
	today                      string
	overdue                    string
	upcoming                   string
	search                     string
	personalSetupTitle         string
	personalSetupDesc          string
	personalStep1Link          string
	personalStep1Desc          string
	personalStep2Label         string
	personalStep2Ph            string
	personalSaveBtn            string
	personalSavedToast         string
	personalSwitchBtn          string
	credModeLabel              string
	credModePersonal           string
	connectTitle               string
	connectDesc                string
	genAuthLink                string
	regenAuthLink              string
	openAuthLink               string
	callbackLabel              string
	callbackPlaceholder        string
	finishConnect              string
	connectSteps               string
	enableAPIStepDesc          string
	connectedToast             string
	connectedNeedEnableToast   string
	disconnectedToast          string
	disconnectBtn              string
	disconnectOnlyBtn          string
	disconnectConfirm          string
	errTitleServiceDisabled    string
	errAdviceServiceDisabled   string
	errTitleInsufficientScope  string
	errAdviceInsufficientScope string
	errTitleAuthExpired        string
	errAdviceAuthExpired       string
	errTitleUpstream           string
	errAdviceUpstream          string
	errDetailLabel             string
	enableTasksAPILink         string
	enabledRetryBtn            string
	retryRefreshBtn            string
	reauthBtn                  string
	replacePersonalBtn         string
	dueDateOnlyNote            string
	emptyList                  string
	create                     string
	review                     string
	confirm                    string
	back                       string
	taskTitle                  string
	notes                      string
	due                        string
	tasklist                   string
	complete                   string
	reopen                     string
	del                        string
	confirmDelete              string
	statusOpen                 string
	statusDone                 string
	partialListsNoteFmt        string
	partialListsMoreNoteFmt    string
	upstreamListsTruncatedFmt  string
	partialTasksPagesNote      string
	partialTasksShownFmt       string
	browseAllListsBtnFmt       string
	listsPageTitleFmt          string
	prevListsPage              string
	nextListsPage              string
}

func pageLang(locale string) string {
	lower := strings.ToLower(strings.TrimSpace(locale))
	if lower == "" {
		return "zh-Hans"
	}
	if i := strings.IndexAny(lower, "-_"); i >= 0 {
		lower = lower[:i]
	}
	switch lower {
	case "zh":
		return "zh-Hans"
	case "ja":
		return "ja"
	default:
		return "en"
	}
}

func textsFor(locale string) uiTexts {
	switch pageLang(locale) {
	case "zh-Hans":
		return uiTexts{
			title:                      "Google 任务",
			all:                        "全部",
			lists:                      "清单",
			today:                      "今天",
			overdue:                    "逾期",
			upcoming:                   "近期",
			search:                     "搜索",
			personalSetupTitle:         "Google Personal 模式一键配置（3 步接通）",
			personalSetupDesc:          "告别繁琐的 External Testing、测试用户白名单、未验证红屏警告与 7 天令牌过期！使用 Google Auth Platform 官方 Personal 模式，3 步完成加密连接。",
			personalStep1Link:          "第 1 步：一键打开 Google Personal 配置页",
			personalStep1Desc:          "创建 Personal 受众与 Desktop AI Agent 客户端并下载 client_secret_*.json。注意：新建项目默认不会自动启用 Google Tasks API，粘贴 JSON 后下一步会提供精准启用直链。",
			personalStep2Label:         "第 2 步：整段粘贴 client_secret_*.json 原文",
			personalStep2Ph:            `{"installed":{"client_id":"...","client_secret":"..."}}`,
			personalSaveBtn:            "保存 Personal 凭据并生成授权链接",
			personalSavedToast:         "已加密保存 Personal JSON 凭据，请完成第 3 步授权",
			personalSwitchBtn:          "更换 Personal JSON",
			credModeLabel:              "当前凭据模式",
			credModePersonal:           "已使用 Personal JSON 凭据",
			connectTitle:               "第 3 步：一键授权连接 Google 账号",
			connectDesc:                "使用 OAuth 2.0 + PKCE (S256) 仅申请 Google Tasks 权限，授权后令牌将以 AES-256-GCM 加密保存在 Hub。",
			genAuthLink:                "一键生成 Google 授权链接",
			regenAuthLink:              "重新生成授权链接",
			openAuthLink:               "一键打开 Google 授权页",
			callbackLabel:              "粘贴回调 URL 或授权码（code）",
			callbackPlaceholder:        "http://localhost/?state=...&code=... 或直接粘贴 code",
			finishConnect:              "完成连接",
			connectSteps:               "1. 点上方按钮在浏览器选账号并点击「允许」。\n2. 跳转后复制地址栏完整 URL（页面提示 localhost 无法访问没关系，地址栏已有 ?state=...&code=...）或仅复制 code。\n3. 粘贴到下方输入框并点击「完成连接」。",
			enableAPIStepDesc:          "重要提示：Google Personal 一键配置页新建项目后默认不会自动启用 Google Tasks API。下载 JSON 后请顺手点击下方按钮开启一次 Tasks API（否则授权后接口会报 403）。",
			connectedToast:             "已成功连接 Google 账号",
			connectedNeedEnableToast:   "Google 授权已成功！当前项目尚未启用 Google Tasks API，请点击启用链接后点「我已启用，立即重试」",
			disconnectedToast:          "已断开 Google 账号连接，可重新授权",
			disconnectBtn:              "断开连接 / 重新授权",
			disconnectOnlyBtn:          "断开连接",
			disconnectConfirm:          "将清除本地加密保存的 Google OAuth 令牌并退出当前账号，确认继续？",
			errTitleServiceDisabled:    "Google Tasks API 尚未启用",
			errAdviceServiceDisabled:   "Google 授权令牌已安全保留，但当前 Google Cloud 项目尚未启用 Google Tasks API。请点击下方按钮前往启用（等待约 10–60 秒），再点击「我已启用，立即重试」。",
			errTitleInsufficientScope:  "缺少 Google Tasks 权限范围",
			errAdviceInsufficientScope: "当前授权令牌缺少 Google Tasks 访问权限，请点击「重新授权 Google」并勾选任务权限。",
			errTitleAuthExpired:        "Google 授权已过期或失效",
			errAdviceAuthExpired:       "Google 拒绝了当前刷新令牌或凭据，请点击「重新授权 Google」或「更换 Personal JSON」。",
			errTitleUpstream:           "Google Tasks 请求失败",
			errAdviceUpstream:          "上游 Google Tasks API 返回错误，可先点击「重试刷新」，或根据下方报错详情排查。",
			errDetailLabel:             "Google 返回详情（已脱敏）",
			enableTasksAPILink:         "前往 Google Cloud 启用 Google Tasks API",
			enabledRetryBtn:            "我已启用，立即重试",
			retryRefreshBtn:            "重试刷新",
			reauthBtn:                  "重新授权 Google",
			replacePersonalBtn:         "更换 Personal JSON",
			dueDateOnlyNote:            "提示：Google Tasks API v1 的截止时间仅精确到日期（YYYY-MM-DD），不支持具体时分。",
			emptyList:                  "当前视图暂无任务",
			create:                     "新建任务",
			review:                     "核对并创建",
			confirm:                    "确认创建",
			back:                       "返回",
			taskTitle:                  "任务标题",
			notes:                      "备注",
			due:                        "截止日期（YYYY-MM-DD，仅日期）",
			tasklist:                   "所属清单",
			complete:                   "标记完成",
			reopen:                     "重新打开",
			del:                        "删除任务",
			confirmDelete:              "确认永久删除",
			statusOpen:                 "未完成",
			statusDone:                 "已完成",
			partialListsNoteFmt:        "部分结果：上方计数与跨清单视图仅统计前 %d / 共 %d 个清单（已省略 %d 个清单）。可进入「清单」分页查看其余清单。",
			partialListsMoreNoteFmt:    "部分结果：上方计数与跨清单视图仅统计前 %d / %d+ 个清单（已省略 %d+ 个清单，上游清单分页已截断）。可进入「清单」分页查看已加载清单。",
			upstreamListsTruncatedFmt:  "部分结果：上游清单分页在 %d 个清单处截断，上方计数与任务不含未加载的其余清单。",
			partialTasksPagesNote:      "部分结果：部分清单的任务超过 2 页扫描上限，当前计数与列表可能未包含全部任务。",
			partialTasksShownFmt:       "当前视图仅展示前 %d / 共 %d 项匹配任务。",
			browseAllListsBtnFmt:       "查看全部清单（%s）",
			listsPageTitleFmt:          "清单（第 %d–%d / 共 %s 个）",
			prevListsPage:              "← 上一页清单",
			nextListsPage:              "下一页清单 →",
		}
	case "ja":
		return uiTexts{
			title:                      "Google タスク",
			all:                        "すべて",
			lists:                      "リスト",
			today:                      "今日",
			overdue:                    "期限超過",
			upcoming:                   "近日",
			search:                     "検索",
			personalSetupTitle:         "Google Personalモード簡単設定（3ステップ）",
			personalSetupDesc:          "External Testing、テストユーザー登録、未確認アプリの警告、7日間のトークン期限切れを回避できます。Google Auth PlatformのPersonalモードを使い、3ステップで暗号化接続を完了します。",
			personalStep1Link:          "ステップ1：Google Personal設定ページを開く",
			personalStep1Desc:          "Personal対象のDesktop AI Agentクライアントを作成し、client_secret_*.jsonをダウンロードします。注意：新規プロジェクトではGoogle Tasks APIは既定で有効になっていません。JSONを貼り付けた次のステップで有効化リンクを表示します。",
			personalStep2Label:         "ステップ2：client_secret_*.jsonの全文を貼り付け",
			personalStep2Ph:            `{"installed":{"client_id":"...","client_secret":"..."}}`,
			personalSaveBtn:            "Personal JSONを保存して認証リンクを生成",
			personalSavedToast:         "Personal JSONを暗号化して保存しました。ステップ3の認証を完了してください",
			personalSwitchBtn:          "Personal JSONを変更",
			credModeLabel:              "認証情報モード",
			credModePersonal:           "Personal JSON認証情報を使用中",
			connectTitle:               "ステップ3：Googleアカウントを認証",
			connectDesc:                "OAuth 2.0 + PKCE (S256)でGoogle Tasks権限のみを要求します。認証後、トークンはPersonaサーバーにAES-256-GCMで暗号化して保存されます。",
			genAuthLink:                "Google認証リンクを生成",
			regenAuthLink:              "認証リンクを再生成",
			openAuthLink:               "Google認証ページを開く",
			callbackLabel:              "コールバックURLまたは認証コード（code）を貼り付け",
			callbackPlaceholder:        "http://localhost/?state=...&code=... またはcodeを貼り付け",
			finishConnect:              "接続を完了",
			connectSteps:               "1. 上のボタンからブラウザーでアカウントを選び、「許可」をクリックします。\n2. リダイレクト後、アドレスバーのURL全体（localhostに接続できない表示になっても?state=...&code=...が含まれています）またはcodeのみをコピーします。\n3. 下の入力欄に貼り付けて「接続を完了」をクリックします。",
			enableAPIStepDesc:          "重要：Google Personal設定ページで新規作成したプロジェクトでは、Google Tasks APIは自動的に有効になりません。下のボタンからあらかじめ有効化してください（未有効のままでは認証後に403エラーになります）。",
			connectedToast:             "Googleアカウントに接続しました",
			connectedNeedEnableToast:   "Google認証が完了しました。Google Tasks APIがまだ有効ではないため、リンクから有効化したあと「有効化済み、今すぐ再試行」を押してください",
			disconnectedToast:          "Googleアカウントの接続を解除しました",
			disconnectBtn:              "接続解除／再認証",
			disconnectOnlyBtn:          "接続解除",
			disconnectConfirm:          "暗号化して保存されたGoogle OAuthトークンを削除し、このGoogleアカウントの接続を解除しますか？",
			errTitleServiceDisabled:    "Google Tasks APIが有効ではありません",
			errAdviceServiceDisabled:   "Google認証トークンは安全に保存されていますが、現在のGoogle CloudプロジェクトでGoogle Tasks APIが無効です。下のリンクから有効化し（約10〜60秒待機）、その後「有効化済み、今すぐ再試行」を押してください。",
			errTitleInsufficientScope:  "Google Tasksの権限スコープが不足しています",
			errAdviceInsufficientScope: "現在のトークンにGoogle Tasksへのアクセス権限がありません。「Googleを再認証」を押してタスクへのアクセスを許可してください。",
			errTitleAuthExpired:        "Google認証の有効期限切れまたは失効",
			errAdviceAuthExpired:       "現在のトークンまたは認証情報がGoogleに拒否されました。「Googleを再認証」または「Personal JSONを変更」を押してください。",
			errTitleUpstream:           "Google Tasksのリクエストに失敗しました",
			errAdviceUpstream:          "Google Tasks APIからエラーが返されました。「再試行して更新」を押すか、下のエラー詳細を確認してください。",
			errDetailLabel:             "Googleエラー詳細（秘匿済み）",
			enableTasksAPILink:         "Google CloudでGoogle Tasks APIを有効化",
			enabledRetryBtn:            "有効化済み、今すぐ再試行",
			retryRefreshBtn:            "再試行して更新",
			reauthBtn:                  "Googleを再認証",
			replacePersonalBtn:         "Personal JSONを変更",
			dueDateOnlyNote:            "注：Google Tasks API v1の期限は日付のみ（YYYY-MM-DD）で、時刻は指定できません。",
			emptyList:                  "このビューにタスクはありません",
			create:                     "新規タスク",
			review:                     "内容を確認",
			confirm:                    "作成を確定",
			back:                       "戻る",
			taskTitle:                  "タイトル",
			notes:                      "メモ",
			due:                        "期限（YYYY-MM-DD・日付のみ）",
			tasklist:                   "タスクリスト",
			complete:                   "完了にする",
			reopen:                     "未完了に戻す",
			del:                        "タスクを削除",
			confirmDelete:              "完全に削除",
			statusOpen:                 "未完了",
			statusDone:                 "完了済み",
			partialListsNoteFmt:        "一部の結果：上の件数と横断ビューは先頭%d/%d件のリストのみを集計しています（%d件を省略）。残りのリストは「リスト」からページ送りして確認できます。",
			partialListsMoreNoteFmt:    "一部の結果：上の件数と横断ビューは先頭%d/%d+件のリストのみを集計しています（%d+件を省略、上位リストのページ取得も上限に達しました）。取得済みリストは「リスト」からページ送りして確認できます。",
			upstreamListsTruncatedFmt:  "一部の結果：上位リストのページ取得は%d件で上限に達しました。件数とタスクには未取得のリストは含まれません。",
			partialTasksPagesNote:      "一部の結果：一部のリストでタスク数が2ページの取得上限を超えたため、件数と一覧にすべてのタスクが含まれていない可能性があります。",
			partialTasksShownFmt:       "このビューでは一致するタスクの先頭%d/%d件のみを表示しています。",
			browseAllListsBtnFmt:       "すべてのリストを表示（%s）",
			listsPageTitleFmt:          "リスト（%d〜%d/%s件）",
			prevListsPage:              "← 前のリスト",
			nextListsPage:              "次のリスト →",
		}
	default:
		return uiTexts{
			title:                      "Google Tasks",
			all:                        "All",
			lists:                      "Lists",
			today:                      "Today",
			overdue:                    "Overdue",
			upcoming:                   "Upcoming",
			search:                     "Search",
			personalSetupTitle:         "Google Personal Mode Quick Setup (3 Steps)",
			personalSetupDesc:          "Skip External Testing, Test Users, unverified app warnings, and 7-day token expiry. Use Google Auth Platform Personal Mode in 3 steps.",
			personalStep1Link:          "Step 1: Open Google Personal Setup Page",
			personalStep1Desc:          "Create a Personal audience Desktop AI Agent client and download client_secret_*.json. Note: Google Tasks API is NOT enabled by default on new projects; a direct enable link is provided in the next step.",
			personalStep2Label:         "Step 2: Paste full client_secret_*.json content",
			personalStep2Ph:            `{"installed":{"client_id":"...","client_secret":"..."}}`,
			personalSaveBtn:            "Save Personal JSON & Generate Auth Link",
			personalSavedToast:         "Personal JSON encrypted and saved; complete Step 3 to authorize",
			personalSwitchBtn:          "Replace Personal JSON",
			credModeLabel:              "Credential Mode",
			credModePersonal:           "Using Personal JSON credentials",
			connectTitle:               "Step 3: Authorize Google Account",
			connectDesc:                "Authorize Google Tasks with OAuth 2.0 + PKCE (S256). Tokens are encrypted with AES-256-GCM on your Hub.",
			genAuthLink:                "Generate Google Authorization Link",
			regenAuthLink:              "Regenerate Authorization Link",
			openAuthLink:               "Open Google Authorization Page",
			callbackLabel:              "Paste callback URL or authorization code",
			callbackPlaceholder:        "http://localhost/?state=...&code=... or code",
			finishConnect:              "Complete Connection",
			connectSteps:               "1. Tap the button above and allow access in your browser.\n2. Copy the full redirected URL from your browser address bar (even if localhost cannot load, ?state=...&code=... is there) or copy the code.\n3. Paste it below and tap Complete Connection.",
			enableAPIStepDesc:          "Important: Google Personal setup does NOT auto-enable Google Tasks API on new projects. Tap the button below to enable Tasks API once (otherwise API requests will return 403).",
			connectedToast:             "Connected to Google Tasks",
			connectedNeedEnableToast:   "Authorized! Google Tasks API is not enabled yet — enable it via the link and tap Retry Now",
			disconnectedToast:          "Disconnected Google account",
			disconnectBtn:              "Disconnect / Re-authorize",
			disconnectOnlyBtn:          "Disconnect",
			disconnectConfirm:          "Clear the encrypted OAuth token and disconnect this Google account?",
			errTitleServiceDisabled:    "Google Tasks API Not Enabled",
			errAdviceServiceDisabled:   "Your Google authorization token is safely saved, but Google Tasks API is disabled in your Google Cloud project. Tap the link below to enable it (wait ~10–60s), then tap I've Enabled It, Retry Now.",
			errTitleInsufficientScope:  "Missing Google Tasks Permission Scope",
			errAdviceInsufficientScope: "Your current token lacks Google Tasks permissions. Tap Re-authorize Google and approve tasks access.",
			errTitleAuthExpired:        "Google Authorization Expired or Revoked",
			errAdviceAuthExpired:       "Google rejected the current token or credentials. Tap Re-authorize Google or Replace Personal JSON.",
			errTitleUpstream:           "Google Tasks Request Failed",
			errAdviceUpstream:          "Google Tasks returned an error. Tap Retry Refresh or inspect the sanitized error details below.",
			errDetailLabel:             "Google Error Details (Sanitized)",
			enableTasksAPILink:         "Enable Google Tasks API in Google Cloud",
			enabledRetryBtn:            "I've Enabled It, Retry Now",
			retryRefreshBtn:            "Retry Refresh",
			reauthBtn:                  "Re-authorize Google",
			replacePersonalBtn:         "Replace Personal JSON",
			dueDateOnlyNote:            "Note: Google Tasks API v1 due dates are date-only (YYYY-MM-DD) without time of day.",
			emptyList:                  "No tasks in this view",
			create:                     "New task",
			review:                     "Review",
			confirm:                    "Confirm create",
			back:                       "Back",
			taskTitle:                  "Title",
			notes:                      "Notes",
			due:                        "Due date (YYYY-MM-DD, date only)",
			tasklist:                   "Task list",
			complete:                   "Mark complete",
			reopen:                     "Reopen",
			del:                        "Delete task",
			confirmDelete:              "Confirm delete",
			statusOpen:                 "Open",
			statusDone:                 "Completed",
			partialListsNoteFmt:        "Partial results: counts and cross-list views cover only the first %d of %d task lists (%d omitted). Open Lists to browse omitted lists.",
			partialListsMoreNoteFmt:    "Partial results: counts and cross-list views cover only the first %d of %d+ task lists (%d+ omitted; upstream list pagination truncated). Open Lists to browse loaded lists.",
			upstreamListsTruncatedFmt:  "Partial results: upstream list pagination stopped at %d task lists; counts and tasks exclude additional lists.",
			partialTasksPagesNote:      "Partial results: one or more task lists exceeded the 2-page scan limit; counts and rows may be incomplete.",
			partialTasksShownFmt:       "Showing the first %d of %d matching tasks in this view.",
			browseAllListsBtnFmt:       "Browse all lists (%s)",
			listsPageTitleFmt:          "Lists (%d–%d of %s)",
			prevListsPage:              "← Previous lists",
			nextListsPage:              "Next lists →",
		}
	}
}
