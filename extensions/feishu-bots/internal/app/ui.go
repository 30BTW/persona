package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (s *Service) renderUI(_ context.Context, _ *ext.UIRequest) (*wire.View, error) {
	return s.buildView(), nil
}

func (s *Service) actionUI(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	switch r.Action {
	case "quick_create_bot":
		botID := strings.TrimSpace(r.Values["quick_bot_id"])
		if botID == "" {
			return &wire.ActionResult{Toast: "请填写 Bot ID"}, nil
		}
		cfg, exists := s.store.GetBot(botID)
		if !exists {
			cfg = store.BotConfig{
				ID:         botID,
				Enabled:    false,
				Domain:     "feishu",
				RouteMode:  store.RoutePerThread,
				PermitMode: store.PermitAskOwner,
			}
		}
		if v := strings.TrimSpace(r.Values["quick_name"]); v != "" {
			cfg.Name = v
		}
		if v, ok := r.Values["quick_system_prompt"]; ok {
			cfg.SystemPrompt = v
		}
		if v := strings.TrimSpace(r.Values["quick_domain"]); v != "" {
			cfg.Domain = feishu.NormalizeRegion(v)
		}
		if v := strings.TrimSpace(r.Values["quick_route_mode"]); v != "" {
			cfg.RouteMode = v
		}
		if v := strings.TrimSpace(r.Values["quick_permit_mode"]); v != "" {
			cfg.PermitMode = v
		}
		enableGroupAll := parseBoolFlag(r.Values["quick_enable_group_all_msg"])
		enableMeeting := parseBoolFlag(r.Values["quick_enable_meeting"])
		if enableMeeting {
			cfg.Meeting.AcceptInvites = true
		}

		saved, err := s.store.UpsertBot(cfg)
		if err != nil {
			return &wire.ActionResult{Toast: "保存机器人草稿失败：" + err.Error()}, nil
		}
		reg, err := s.StartRegistration(ctx, RegisterStartOpts{
			BotID:             saved.ID,
			Region:            saved.Domain,
			AppID:             saved.AppID,
			EnableGroupAllMsg: enableGroupAll,
			EnableMeeting:     enableMeeting,
		})
		if err != nil {
			return &wire.ActionResult{Toast: "发起飞书一键创建失败：" + err.Error(), View: s.buildView()}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」生成飞书授权链接，请打开链接完成确认（后台自动轮询上线）", saved.Name),
			View:  s.buildView(),
		}, nilWithUnused(reg)

	case "start_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		cfg, ok := s.store.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView()}, nil
		}
		enableGroupAll := parseBoolFlag(r.Values["enable_group_all_msg"])
		if !enableGroupAll && len(cfg.Rules) > 0 {
			enableGroupAll = true
		}
		enableMeeting := parseBoolFlag(r.Values["enable_meeting"]) || cfg.Meeting.AutoJoin || cfg.Meeting.AcceptInvites || cfg.Meeting.QAEnabled
		if _, err := s.StartRegistration(ctx, RegisterStartOpts{
			BotID:             cfg.ID,
			Region:            cfg.Domain,
			AppID:             cfg.AppID,
			EnableGroupAllMsg: enableGroupAll,
			EnableMeeting:     enableMeeting,
		}); err != nil {
			return &wire.ActionResult{Toast: "发起飞书扫码绑定失败：" + err.Error(), View: s.buildView()}, nil
		}
		return &wire.ActionResult{
			Toast: fmt.Sprintf("已为「%s」生成飞书授权链接，点击上方链接完成授权即可自动上线", cfg.Name),
			View:  s.buildView(),
		}, nil

	case "check_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		reg, ok, err := s.PollRegistrationOnce(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "检查授权状态失败：" + err.Error(), View: s.buildView()}, nil
		}
		if !ok {
			return &wire.ActionResult{Toast: "没有正在进行的授权任务", View: s.buildView()}, nil
		}
		switch reg.Status {
		case store.RegStatusCompleted:
			return &wire.ActionResult{Toast: fmt.Sprintf("授权完成！应用 %s 已绑定并启动连接", reg.AppID), View: s.buildView()}, nil
		case store.RegStatusPending:
			return &wire.ActionResult{Toast: "仍在等待飞书端确认授权，后台会持续自动检查", View: s.buildView()}, nil
		default:
			return &wire.ActionResult{Toast: "授权未完成：" + firstNonEmpty(reg.LastError, reg.Status), View: s.buildView()}, nil
		}

	case "cancel_register_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		removed, err := s.CancelRegistration(ctx, botID)
		if err != nil {
			return &wire.ActionResult{Toast: "取消创建失败：" + err.Error(), View: s.buildView()}, nil
		}
		if !removed {
			return &wire.ActionResult{Toast: "未找到待授权任务", View: s.buildView()}, nil
		}
		return &wire.ActionResult{Toast: "已取消机器人 " + botID + " 的飞书授权任务", View: s.buildView()}, nil

	case "save_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		if botID == "" {
			return &wire.ActionResult{Toast: "请填写 Bot ID"}, nil
		}
		cfg, exists := s.store.GetBot(botID)
		if !exists {
			cfg = store.BotConfig{ID: botID, Enabled: true, Domain: "feishu", RouteMode: store.RoutePerThread, PermitMode: store.PermitAskOwner}
		}
		if v := strings.TrimSpace(r.Values["name"]); v != "" {
			cfg.Name = v
		}
		if v := strings.TrimSpace(r.Values["domain"]); v != "" {
			cfg.Domain = feishu.NormalizeRegion(v)
		}
		if v := strings.TrimSpace(r.Values["app_id"]); v != "" {
			cfg.AppID = v
		}
		if v := strings.TrimSpace(r.Values["app_secret"]); v != "" {
			cfg.AppSecret = v
		}
		if v := strings.TrimSpace(r.Values["meeting_calendar_user_token"]); v != "" {
			cfg.Meeting.CalendarUserToken = v
		}
		if (cfg.AppSecret != "" || cfg.Meeting.CalendarUserToken != "") && !s.store.HasKeyRing() {
			_ = s.ensureKeyRing(ctx)
		}
		if v := strings.TrimSpace(r.Values["owner_open_id"]); v != "" {
			cfg.OwnerOpenID = v
		}
		if v, ok := r.Values["system_prompt"]; ok {
			cfg.SystemPrompt = v
		}
		if v := strings.TrimSpace(r.Values["route_mode"]); v != "" {
			cfg.RouteMode = v
		}
		if v := strings.TrimSpace(r.Values["permit_mode"]); v != "" {
			cfg.PermitMode = v
		}
		if v := strings.TrimSpace(r.Values["meeting_keywords"]); v != "" {
			var kws []string
			for _, part := range strings.Split(v, ",") {
				if p := strings.TrimSpace(part); p != "" {
					kws = append(kws, p)
				}
			}
			cfg.Meeting.TitleKeywords = kws
			cfg.Meeting.AutoJoin = true
			cfg.Meeting.AcceptInvites = true
		}
		if v, ok := r.Values["meeting_qa_enabled"]; ok && strings.TrimSpace(v) != "" {
			cfg.Meeting.QAEnabled = strings.EqualFold(strings.TrimSpace(v), "true")
		}
		if v, ok := r.Values["meeting_wake_keywords"]; ok {
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				var kws []string
				for _, part := range strings.Split(trimmed, ",") {
					if p := strings.TrimSpace(part); p != "" {
						kws = append(kws, p)
					}
				}
				cfg.Meeting.WakeKeywords = kws
			} else if !exists {
				cfg.Meeting.WakeKeywords = nil
			}
		}
		if v := strings.TrimSpace(r.Values["meeting_qa_cooldown_sec"]); v != "" {
			sec, err := strconv.Atoi(v)
			if err != nil {
				return &wire.ActionResult{Toast: "保存失败：会中问答冷却秒数必须为整数"}, nil
			}
			cfg.Meeting.QACooldownSec = sec
		}
		if v := strings.TrimSpace(r.Values["meeting_space"]); v != "" {
			cfg.Meeting.Space = v
		}
		if v := strings.TrimSpace(r.Values["meeting_launcher"]); v != "" {
			cfg.Meeting.Launcher = v
		}
		if v := strings.TrimSpace(r.Values["meeting_model"]); v != "" {
			cfg.Meeting.Model = v
		}
		if v, ok := r.Values["meeting_effort"]; ok && strings.TrimSpace(v) != "" {
			if strings.EqualFold(strings.TrimSpace(v), "default") {
				cfg.Meeting.Effort = ""
			} else {
				cfg.Meeting.Effort = strings.TrimSpace(v)
			}
		}
		if v, ok := r.Values["meeting_ack_reaction"]; ok {
			trimmed := strings.TrimSpace(v)
			if trimmed != "" || !exists {
				cfg.Meeting.AckReaction = trimmed
			}
		}
		if _, err := s.store.UpsertBot(cfg); err != nil {
			return &wire.ActionResult{Toast: "保存失败：" + err.Error()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{Toast: "已保存机器人 " + cfg.Name, View: s.buildView()}, nil

	case "toggle_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		cfg, ok := s.store.GetBot(botID)
		if !ok {
			return &wire.ActionResult{Toast: "未找到机器人"}, nil
		}
		cfg.Enabled = !cfg.Enabled
		if _, err := s.store.UpsertBot(cfg); err != nil {
			return &wire.ActionResult{Toast: "切换失败：" + err.Error()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{View: s.buildView()}, nil

	case "delete_bot":
		botID := strings.TrimSpace(r.Values["bot_id"])
		s.stopRegistrationPoller(botID)
		deleted, err := s.store.DeleteBot(botID)
		if err != nil {
			return &wire.ActionResult{Toast: "删除失败：" + err.Error()}, nil
		}
		if !deleted {
			return &wire.ActionResult{Toast: "未找到机器人 " + botID, View: s.buildView()}, nil
		}
		s.syncAllRunners()
		return &wire.ActionResult{Toast: "已删除机器人 " + botID, View: s.buildView()}, nil

	case "scan_meetings":
		joined := s.meeting.ScanAutoJoin(ctx, s.store.ListBots(), s.clientFor)
		return &wire.ActionResult{Toast: fmt.Sprintf("已检查日历自动入会，本次加入 %d 场会议", joined), View: s.buildView()}, nil
	}

	return &wire.ActionResult{View: s.buildView()}, nil
}

func nilWithUnused(_ store.PendingRegistration) error { return nil }

func parseBoolFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

func (s *Service) buildView() *wire.View {
	now := s.now()
	bots := s.store.ListBots()
	regs := s.store.ListRegistrations()
	regByBot := make(map[string]store.PendingRegistration, len(regs))
	for _, r := range regs {
		regByBot[r.BotID] = r
	}

	sections := make([]wire.Section, 0, 5)

	// 1. Active / recent one-click registration status section (shown prominently when present).
	if len(regs) > 0 {
		var regItems []wire.Component
		for _, reg := range regs {
			badgeText, badgeTone := registrationBadge(reg, now)
			sub := registrationSubtitle(reg, now)
			regItems = append(regItems, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "reg-row-" + reg.BotID,
				Title:    fmt.Sprintf("飞书一键授权：%s（%s）", reg.BotID, feishu.NormalizeRegion(reg.Region)),
				Subtitle: sub,
				Badge:    &wire.Badge{Text: badgeText, Tone: badgeTone},
			})
			if reg.Status == store.RegStatusPending && isHTTPSURL(reg.VerificationURL) {
				linkTitle := "打开飞书授权页完成一键创建"
				if reg.UserCode != "" {
					linkTitle = fmt.Sprintf("打开飞书授权页（授权码 %s）", reg.UserCode)
				}
				regItems = append(regItems, wire.Component{
					Type:  wire.ComponentLink,
					Key:   "reg-link-" + reg.BotID,
					Title: linkTitle,
					URL:   reg.VerificationURL,
				})
				regItems = append(regItems, wire.Component{
					Type:   wire.ComponentButton,
					Key:    "reg-check-" + reg.BotID,
					Title:  "检查授权状态",
					Role:   "normal",
					Action: &wire.Action{ID: "check_register_bot", Values: map[string]string{"bot_id": reg.BotID}},
				})
				regItems = append(regItems, wire.Component{
					Type:   wire.ComponentButton,
					Key:    "reg-cancel-" + reg.BotID,
					Title:  "取消创建",
					Role:   "destructive",
					Action: &wire.Action{ID: "cancel_register_bot", Confirm: "确认取消该机器人的飞书授权任务吗？", Values: map[string]string{"bot_id": reg.BotID}},
				})
			} else {
				if reg.ConfigureNote != "" {
					regItems = append(regItems, wire.Component{
						Type:  wire.ComponentText,
						Key:   "reg-note-" + reg.BotID,
						Style: wire.TextStyleSecondary,
						Text:  clipText(reg.ConfigureNote, 600),
					})
				}
				if reg.AppID != "" {
					if consoleURL := feishu.AppConsoleURL(reg.Region, reg.AppID); isHTTPSURL(consoleURL) {
						regItems = append(regItems, wire.Component{
							Type:  wire.ComponentLink,
							Key:   "reg-console-" + reg.BotID,
							Title: "打开飞书开放平台控制台 (" + reg.AppID + ")",
							URL:   consoleURL,
						})
					}
				}
				regItems = append(regItems, wire.Component{
					Type:   wire.ComponentButton,
					Key:    "reg-clear-" + reg.BotID,
					Title:  "关闭此状态卡片",
					Role:   "normal",
					Action: &wire.Action{ID: "cancel_register_bot", Values: map[string]string{"bot_id": reg.BotID}},
				})
			}
		}
		sections = append(sections, wire.Section{
			Key:   "registrations",
			Title: "飞书一键授权进度",
			Items: regItems,
		})
	}

	// 2. Primary default path: One-click scan/link Feishu bot creation (no App ID / App Secret needed).
	quickItems := []wire.Component{
		{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "无需手动去飞书开放平台建应用或复制 App Secret：填写基本信息后点击一键创建，在飞书确认授权即可自动配置权限、长连接事件、提交发布并上线。",
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "quick_bot_id", Label: "Bot ID", Placeholder: "例如 hello-bot / oncall-bot"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "quick_name", Label: "机器人名称", Placeholder: "例如 Oncall 排查助手"},
		{Type: wire.ComponentField, Kind: wire.FieldKindMultiline, Name: "quick_system_prompt", Label: "专属系统提示词", Placeholder: "输入该机器人的角色定位、回复风格、诊断纪律…"},
		{
			Type: wire.ComponentField, Name: "quick_domain", Label: "飞书账号域（猜错会在轮询时自动纠正）", Kind: wire.FieldKindChoice, Value: "feishu",
			Choices: []wire.Choice{
				{Value: "feishu", Title: "国内飞书 (feishu.cn)"},
				{Value: "lark", Title: "国际 Lark (larksuite.com)"},
			},
		},
		{
			Type: wire.ComponentField, Name: "quick_route_mode", Label: "会话路由（均不进主对话）", Kind: wire.FieldKindChoice, Value: store.RoutePerThread,
			Choices: []wire.Choice{
				{Value: store.RoutePerThread, Title: "按话题/线程隔离（推荐）"},
				{Value: store.RoutePerChat, Title: "按群/私聊隔离"},
				{Value: store.RouteNewEach, Title: "每次消息新开对话"},
			},
		},
		{
			Type: wire.ComponentField, Name: "quick_permit_mode", Label: "非 Owner 群内 @ 放行策略", Kind: wire.FieldKindChoice, Value: store.PermitAskOwner,
			Choices: []wire.Choice{
				{Value: store.PermitAskOwner, Title: "私聊 Owner 发授权卡（支持本群永久放行）"},
				{Value: store.PermitOwnerOnly, Title: "仅 Owner 可用"},
				{Value: store.PermitAllowAll, Title: "全员放行"},
			},
		},
		{
			Type: wire.ComponentField, Name: "quick_enable_group_all_msg", Label: "群免 @ 主动分诊 / 监听群消息（含机器人消息三件套权限）", Kind: wire.FieldKindChoice, Value: "false",
			Choices: []wire.Choice{
				{Value: "false", Title: "仅基础消息权限（私聊与 @ 机器人，审批更轻量）"},
				{Value: "true", Title: "申请群免 @ 与含机器人消息权限（适合告警群/主动分诊）"},
			},
		},
		{
			Type: wire.ComponentField, Name: "quick_enable_meeting", Label: "飞书会议自动参会能力（可选）", Kind: wire.FieldKindChoice, Value: "false",
			Choices: []wire.Choice{
				{Value: "false", Title: "暂不申请会议权限"},
				{Value: "true", Title: "同时申请飞书会议权限与事件"},
			},
		},
		{
			Type:   wire.ComponentButton,
			Key:    "quick-create-submit",
			Title:  "保存并一键创建飞书应用",
			Role:   "normal",
			Action: &wire.Action{ID: "quick_create_bot"},
		},
	}
	sections = append(sections, wire.Section{
		Key:   "quick_create",
		Title: "一键飞书扫码创建机器人",
		Items: quickItems,
	})

	// 3. Configured bots list (with one-click bind action on draft bots missing AppID/AppSecret).
	var botItems []wire.Component
	if len(bots) == 0 {
		botItems = append(botItems, wire.Component{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "尚未配置飞书机器人。使用上方「一键飞书扫码创建机器人」即可免手工配置快速上线多只独立机器人。",
		})
	}
	for _, b := range bots {
		statusText := "已停用"
		tone := wire.ToneNeutral
		reg, hasReg := regByBot[b.ID]
		missingCreds := strings.TrimSpace(b.AppID) == "" || strings.TrimSpace(b.AppSecret) == ""
		if secErr := s.store.BotSecretError(b.ID); secErr != "" {
			statusText = "密钥错误"
			tone = wire.ToneDanger
		} else if store.IsSealed(b.AppSecret) || store.IsSealed(b.Meeting.CalendarUserToken) {
			statusText = "凭据已锁定"
			tone = wire.ToneDanger
		} else if hasReg && reg.Status == store.RegStatusPending {
			statusText = "等待授权"
			tone = wire.ToneCaution
		} else if missingCreds {
			statusText = "待绑定应用"
			tone = wire.ToneCaution
		} else if b.Enabled {
			statusText = "连接中"
			tone = wire.ToneCaution
			if r := s.currentRunner(b.ID); r != nil {
				st := r.conn.State()
				if st.Connected {
					statusText = "已连接"
					tone = wire.TonePositive
				} else if st.Error != "" {
					statusText = "异常"
					tone = wire.ToneDanger
				}
			}
		}
		sub := fmt.Sprintf("AppID: %s · 路由: %s · 规则: %d · 自动参会: %v · 会中问答: %v",
			firstNonEmpty(b.AppID, "未绑定"), b.RouteMode, len(b.Rules), b.Meeting.AutoJoin || b.Meeting.AcceptInvites, b.Meeting.QAEnabled)
		if b.SystemPrompt != "" {
			sub += " · 提示词: " + clipText(b.SystemPrompt, 32)
		}
		var actions []wire.RowAction
		if missingCreds {
			actions = append(actions, wire.RowAction{
				Title:  "一键扫码绑定应用",
				Action: wire.Action{ID: "start_register_bot", Values: map[string]string{"bot_id": b.ID}},
			})
		}
		actions = append(actions,
			wire.RowAction{Title: "启用/停用", Action: wire.Action{ID: "toggle_bot", Values: map[string]string{"bot_id": b.ID}}},
			wire.RowAction{Title: "删除", Role: "destructive", Action: wire.Action{ID: "delete_bot", Confirm: "确认删除机器人 " + b.Name + " 及其加密凭据吗？", Values: map[string]string{"bot_id": b.ID}}},
		)
		botItems = append(botItems, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "bot-" + b.ID,
			Title:    b.Name + " (" + b.ID + ")",
			Subtitle: sub,
			Badge:    &wire.Badge{Text: statusText, Tone: tone},
			Actions:  actions,
		})
	}
	sections = append(sections, wire.Section{
		Key:   "bots",
		Title: fmt.Sprintf("已配置机器人（%d）", len(bots)),
		Items: botItems,
	})

	// 4. Advanced manual credentials / full configuration editor (backward-compatible).
	formItems := []wire.Component{
		{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "已有飞书自建应用或需要细调会议、提示词、日历令牌等参数时使用；App Secret 与日历令牌均由宿主 AES-256-GCM 密钥加密保存。",
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "bot_id", Label: "Bot ID", Placeholder: "例如 oncall-bot / review-bot"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "name", Label: "机器人名称", Placeholder: "例如 Oncall 排查助手"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "app_id", Label: "飞书 App ID", Placeholder: "cli_xxxxxxxx"},
		{Type: wire.ComponentField, Kind: wire.FieldKindSecret, Name: "app_secret", Label: "飞书 App Secret", Placeholder: "留空则保留原 Secret"},
		{
			Type: wire.ComponentField, Name: "domain", Label: "账号域", Kind: wire.FieldKindChoice, Value: "feishu",
			Choices: []wire.Choice{
				{Value: "feishu", Title: "国内飞书 (feishu)"},
				{Value: "lark", Title: "国际 Lark (lark)"},
			},
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "owner_open_id", Label: "Owner Open ID（可选）", Placeholder: "ou_xxxxxxxx"},
		{Type: wire.ComponentField, Kind: wire.FieldKindMultiline, Name: "system_prompt", Label: "专属系统提示词", Placeholder: "输入该机器人的角色定位、回复风格、诊断纪律…"},
		{
			Type: wire.ComponentField, Name: "route_mode", Label: "会话路由（均不进主对话）", Kind: wire.FieldKindChoice, Value: store.RoutePerThread,
			Choices: []wire.Choice{
				{Value: store.RoutePerThread, Title: "按话题/线程隔离（推荐）"},
				{Value: store.RoutePerChat, Title: "按群/私聊隔离"},
				{Value: store.RouteNewEach, Title: "每次消息新开对话"},
			},
		},
		{
			Type: wire.ComponentField, Name: "permit_mode", Label: "非 Owner 群内 @ 放行策略", Kind: wire.FieldKindChoice, Value: store.PermitAskOwner,
			Choices: []wire.Choice{
				{Value: store.PermitAskOwner, Title: "私聊 Owner 发授权卡（支持本群永久放行）"},
				{Value: store.PermitOwnerOnly, Title: "仅 Owner 可用"},
				{Value: store.PermitAllowAll, Title: "全员放行"},
			},
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_keywords", Label: "自动入会标题关键词（逗号分隔，可选）", Placeholder: "例如 评审,复盘,周会"},
		{Type: wire.ComponentField, Kind: wire.FieldKindSecret, Name: "meeting_calendar_user_token", Label: "飞书日历 User Token（自动入会可选）", Placeholder: "留空则保留原令牌（加密保存）"},
		{
			Type: wire.ComponentField, Name: "meeting_qa_enabled", Label: "会中只读文字问答（仅显式唤醒触发，默认关闭）", Kind: wire.FieldKindChoice, Value: "false",
			Choices: []wire.Choice{
				{Value: "false", Title: "关闭（仅记录字幕与会后纪要）"},
				{Value: "true", Title: "开启（每场会议独立会话，严格只读唤醒问答）"},
			},
		},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_wake_keywords", Label: "会中唤醒词（逗号分隔，留空回退机器人名称或 @）", Placeholder: "例如 助手,小助,bot"},
		{Type: wire.ComponentField, Kind: wire.FieldKindNumber, Name: "meeting_qa_cooldown_sec", Label: "会中问答冷却秒数（默认 10 秒）", Placeholder: "10"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_space", Label: "会中会话空间 Space（可选，缺省回退机器人 Space）", Placeholder: "留空使用默认"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_launcher", Label: "会中问答执行器 Launcher（可选，低延迟推荐）", Placeholder: "留空回退机器人默认执行器"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_model", Label: "会中问答轻量模型（可选）", Placeholder: "例如快速响应模型 ID"},
		{Type: wire.ComponentField, Kind: wire.FieldKindText, Name: "meeting_ack_reaction", Label: "会中唤醒确认表情（可选，飞书表情 key，留空不发）", Placeholder: "例如 OK、THUMBSUP 或 Get"},
		{
			Type: wire.ComponentField, Name: "meeting_effort", Label: "会中问答思考档位（可选）", Kind: wire.FieldKindChoice, Value: "default",
			Choices: []wire.Choice{
				{Value: "default", Title: "跟随默认"},
				{Value: "none", Title: "关闭思考 (none)"},
				{Value: "minimal", Title: "极低 (minimal)"},
				{Value: "low", Title: "低 (low)"},
				{Value: "medium", Title: "中 (medium)"},
				{Value: "high", Title: "高 (high)"},
			},
		},
		{Type: wire.ComponentButton, Title: "保存并启动机器人", Role: "normal", Action: &wire.Action{ID: "save_bot"}},
	}
	sections = append(sections, wire.Section{
		Key:         "add_bot",
		Title:       "高级：手动填写已有应用凭据 / 编辑配置",
		Collapsible: wire.SectionFoldFlagTrue,
		Collapsed:   wire.SectionFoldFlagTrue,
		Items:       formItems,
	})

	// 5. Meeting auto-join records.
	meetings := s.store.ListMeetings("")
	var meetingItems []wire.Component
	if len(meetings) == 0 {
		meetingItems = append(meetingItems, wire.Component{
			Type:  wire.ComponentText,
			Style: wire.TextStyleSecondary,
			Text:  "暂无参会记录。可为任意机器人配置自动参会关键词（或直接邀请机器人入会），同场会议会自动互斥避免 121007 冲突。",
		})
	} else {
		for i, m := range meetings {
			if i >= 10 {
				break
			}
			meetingItems = append(meetingItems, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "mt-" + m.ID,
				Title:    firstNonEmpty(m.Topic, m.MeetingNo, m.MeetingID),
				Subtitle: fmt.Sprintf("Bot: %s · 状态: %s · 字幕行: %d", m.BotID, m.Status, m.LinesCount),
			})
		}
	}
	meetingItems = append(meetingItems, wire.Component{
		Type:   wire.ComponentButton,
		Title:  "立即检查日历自动入会",
		Action: &wire.Action{ID: "scan_meetings"},
	})
	sections = append(sections, wire.Section{
		Key:   "meetings",
		Title: "飞书会议自动参会",
		Items: meetingItems,
	})

	return &wire.View{
		Title:    "飞书多机器人",
		Sections: sections,
	}
}

func registrationBadge(reg store.PendingRegistration, now time.Time) (string, string) {
	switch reg.Status {
	case store.RegStatusCompleted:
		return "已完成", wire.TonePositive
	case store.RegStatusExpired:
		return "已过期", wire.ToneDanger
	case store.RegStatusDenied:
		return "已拒绝", wire.ToneDanger
	case store.RegStatusFailed:
		return "失败", wire.ToneDanger
	default:
		if !reg.ExpiresAt.IsZero() && !now.Before(reg.ExpiresAt) {
			return "已过期", wire.ToneDanger
		}
		return "等待确认", wire.ToneCaution
	}
}

func registrationSubtitle(reg store.PendingRegistration, now time.Time) string {
	switch reg.Status {
	case store.RegStatusCompleted:
		parts := []string{"AppID: " + firstNonEmpty(reg.AppID, "-")}
		if reg.OwnerOpenID != "" {
			parts = append(parts, "Owner: "+reg.OwnerOpenID)
		}
		return strings.Join(parts, " · ")
	case store.RegStatusPending:
		var parts []string
		if reg.UserCode != "" {
			parts = append(parts, "授权码: "+reg.UserCode)
		}
		if !reg.ExpiresAt.IsZero() {
			rem := reg.ExpiresAt.Sub(now)
			if rem > 0 {
				mins := int(rem.Minutes())
				secs := int(rem.Seconds()) % 60
				parts = append(parts, fmt.Sprintf("剩余 %d分%02d秒", mins, secs))
			} else {
				parts = append(parts, "已超时")
			}
		}
		if reg.IntervalSec > 0 {
			parts = append(parts, fmt.Sprintf("自动轮询 %ds", reg.IntervalSec))
		}
		if reg.LastError != "" {
			parts = append(parts, clipText(reg.LastError, 80))
		}
		return strings.Join(parts, " · ")
	default:
		return firstNonEmpty(clipText(reg.LastError, 160), "状态: "+reg.Status)
	}
}

func isHTTPSURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "https://")
}
