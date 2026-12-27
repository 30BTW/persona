module github.com/nwverse/persona-extensions/extensions/spaces

go 1.27.1

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	golang.org/x/net v0.62.0
)
