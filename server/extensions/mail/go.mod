module github.com/nwverse/persona/server/extensions/mail

go 1.25.0

require (
	github.com/emersion/go-message v0.18.2
	github.com/nwverse/persona/sdk/go v0.0.0
)

require golang.org/x/text v0.40.0 // indirect

replace github.com/nwverse/persona/sdk/go => ../../../sdk/go
