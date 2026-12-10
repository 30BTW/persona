{{if eq .Language "日本語"}}{{if .Described}}種類：{{.Described}}
{{else if eq .Source "github"}}{{template "inbox/kinds/github" .}}
{{else if eq .Source "imessage"}}{{template "inbox/kinds/imessage" .}}
{{else if eq .Source "larkcli"}}{{template "inbox/kinds/larkcli" .}}
{{else if eq .Kind "dm"}}種類：Lark の個人チャット
{{else if eq .Kind "mention"}}{{if and .AtAll (not .AtMe)}}種類：Lark グループの全員宛てメンション（ユーザー個人へのメンションではない）
{{- else}}種類：Lark グループでユーザー本人がメンションされた；「（@了我）」の印がついたメッセージのみが本人宛てで、印のない新着メッセージは本人へのメンションではない{{end}}
{{else if eq .Kind "group"}}種類：Lark グループの新着メッセージ（ユーザーへのメンションなし）
{{else if eq .Kind "bot"}}種類：Lark のボット / アプリからのメッセージ
{{else if eq .Kind "doc"}}{{if eq .DocNotice "mention"}}種類：Lark ドキュメントでユーザー本人がメンションされた（表や多次元テーブルの行の対応や状態変更が必要な場合もある）
{{- else if eq .DocNotice "reply"}}種類：ユーザーが参加したことのある Lark ドキュメントのコメント欄に新しい返信があった。これは本人へのメンションではない：本文中の @ は別の人であり、本人に明確に尋ねているか対応や変更を求めている場合のみ本人が必要、そうでなければ知るだけでよい
{{- else if eq .DocNotice "comment"}}種類：ユーザーの（またはフォロー中の）Lark ドキュメントに新しいコメントがあった。本人へのメンションはない；多くは知るだけでよく、コメントが明確に本人の対応を求めている場合のみ本人が必要
{{- else if eq .DocNotice "share"}}種類：誰かが Lark ドキュメントをユーザーと共有した。付言が明確に本人の確認や対応を求めていない限り、知るだけでよい
{{- else}}種類：Lark ドキュメントの通知（本人がメンションされたかは不明。本人を探しているはずだと決めつけず、本文で判断する）{{end}}
{{else if eq .Kind "moment"}}種類：Lark Moments（社内全体への公開投稿）でユーザーの投稿やコメントへの返信、またはメンションがある。多くは雑談や賛同で、質問や応答の依頼がある場合だけ対応が必要
{{else if eq .Kind "mail"}}{{if .MailDirect}}種類：ユーザー宛てのメール
{{else}}種類：CC、一斉送信、メーリングリストのメール
{{end}}{{end}}{{if .Latest}}
最新のメッセージ：{{ctx .Latest}}

会話の文脈（以前のメッセージを含む）：
{{end}}{{ctx .Context}}{{else if .Language}}{{if .Described}}Type: {{.Described}}
{{else if eq .Source "github"}}{{template "inbox/kinds/github" .}}
{{else if eq .Source "imessage"}}{{template "inbox/kinds/imessage" .}}
{{else if eq .Source "larkcli"}}{{template "inbox/kinds/larkcli" .}}
{{else if eq .Kind "dm"}}Type: Lark direct message
{{else if eq .Kind "mention"}}{{if and .AtAll (not .AtMe)}}Type: an @everyone message in a Lark group (not a personal mention of the user)
{{- else}}Type: the user personally was mentioned in a Lark group; only a message marked “（@了我）” is addressed to them — a new message without the mark does not mention them{{end}}
{{else if eq .Kind "group"}}Type: new Lark group message (not mentioning the user)
{{else if eq .Kind "bot"}}Type: message from a Lark bot / app
{{else if eq .Kind "doc"}}{{if eq .DocNotice "mention"}}Type: the user personally was mentioned in a Lark document (a spreadsheet or multidimensional table may need a row followed up or its status changed)
{{- else if eq .DocNotice "reply"}}Type: a new reply landed in a Lark document comment thread the user took part in. This does not mean the user was mentioned: an @ in the body names someone else; the user is needed only when the reply clearly asks them something or wants them to act, otherwise a glance is enough
{{- else if eq .DocNotice "comment"}}Type: a new comment landed on a Lark document the user owns (or follows), with no mention of them; most are a glance only, needing the user only when the comment clearly asks them to act
{{- else if eq .DocNotice "share"}}Type: someone shared a Lark document with the user; a glance is enough unless the note clearly asks them to look at or handle something
{{- else}}Type: a Lark document notice (unclear whether the user personally was mentioned; do not assume it is looking for them — judge by the body){{end}}
{{else if eq .Kind "moment"}}Type: someone commented on the user's post, replied to their comment or mentioned them in Lark Moments (company-wide public posts, like a social feed); most are chatter or appreciation, needing the user only for a question or a requested response
{{else if eq .Kind "mail"}}{{if .MailDirect}}Type: email sent directly to the user
{{else}}Type: email copied to the user, bulk mail or a mailing list
{{end}}{{end}}{{if .Latest}}
Newest message: {{ctx .Latest}}

Conversation context (including earlier messages):
{{end}}{{ctx .Context}}{{else}}{{if .Described}}类型：{{.Described}}
{{else if eq .Source "github"}}{{template "inbox/kinds/github" .}}
{{else if eq .Source "imessage"}}{{template "inbox/kinds/imessage" .}}
{{else if eq .Source "larkcli"}}{{template "inbox/kinds/larkcli" .}}
{{else if eq .Kind "dm"}}类型：飞书私聊
{{else if eq .Kind "mention"}}{{if and .AtAll (not .AtMe)}}类型：飞书群里 @ 所有人的消息（没有单独 @ 用户）
{{- else}}类型：飞书群里 @ 了用户；以带「（@了我）」标记的消息为准，没有标记的新消息不是在 @ 用户{{end}}
{{else if eq .Kind "group"}}类型：飞书群的新消息（没有 @ 用户）
{{else if eq .Kind "bot"}}类型：飞书机器人 / 应用发来的消息
{{else if eq .Kind "doc"}}{{if eq .DocNotice "mention"}}类型：飞书云文档里有人 @ 了用户本人（表格、多维表格里可能要用户跟进某一行、改状态）
{{- else if eq .DocNotice "reply"}}类型：用户参与过的飞书云文档评论串里有了新回复。这不代表 @ 了用户：正文里 @ 的名字是别人；只有明确在问用户、要用户回应或改东西时才需要用户，否则知悉即可
{{- else if eq .DocNotice "comment"}}类型：用户的（或关注的）飞书云文档里有了新评论，没有 @ 用户；多数知悉即可，评论明确要用户处理时才需要用户
{{- else if eq .DocNotice "share"}}类型：有人把飞书云文档分享给了用户；知悉即可，除非附言明确要用户看或处理
{{- else}}类型：飞书云文档通知（不确定是否 @ 了用户本人，不要预设是在找用户；按正文判断）{{end}}
{{else if eq .Kind "moment"}}类型：公司圈（飞书 Moments，公司内的公开动态，类似朋友圈）里有人评论了用户的帖子、回复了用户的评论或 @ 了用户；多数是闲聊和捧场，有人在问用户问题、要用户回应时才需要用户
{{else if eq .Kind "mail"}}{{if .MailDirect}}类型：邮件（直接发给用户）
{{else}}类型：邮件（抄送、群发或邮件列表）
{{end}}{{end}}{{if .Latest}}本次新消息：{{ctx .Latest}}

会话上下文（含较早消息）：
{{end}}{{ctx .Context}}{{end}}
