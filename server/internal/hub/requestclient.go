package hub

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extwire"
)

type requestClient struct {
	Platform       string
	Channel        string
	Version        string
	Instance       string
	ClientProtocol int
	MinHubProtocol int
	Build          int64
}

func headerClient(r *http.Request) (client requestClient) {
	if !compat.HeaderConflict(r.Header, "X-Persona-Client") {
		client = parseRequestClient(r.Header.Get("X-Persona-Client"))
	}
	client.Instance = compat.ParseClientInstance(r.Header.Get("X-Persona-Client-Instance"))
	return client
}

func declaredClient(r *http.Request) requestClient {
	client, ok := r.Context().Value(requestClientKey{}).(requestClient)
	if !ok { // Peer forwarding enters the authenticated API without logRequests.
		client = headerClient(r)
	}
	var query url.Values
	if r.URL.Path == "/api/v1/ws" {
		query = r.URL.Query()
		if r.Header.Get("X-Persona-Client") == "" && strings.EqualFold(query.Get("platform"), "web") {
			client.Platform = "web"
		}
	}
	number := func(header, param string) int {
		value, err := strconv.Atoi(cmp.Or(r.Header.Get(header), query.Get(param)))
		if err != nil || value < 0 {
			return 0
		}
		return value
	}
	client.ClientProtocol = number("X-Persona-Client-Protocol", "client_protocol")
	client.MinHubProtocol = number("X-Persona-Min-Hub-Protocol", "min_hub_protocol")
	client.Build = compat.ParseClientBuild(cmp.Or(r.Header.Get("X-Persona-App-Build"), query.Get("app_build")))
	client.Channel = compat.ParseClientChannel(cmp.Or(r.Header.Get("X-Persona-Channel"), query.Get("channel")))
	return client
}

type requestClientKey struct{}

func requestClientOf(ctx context.Context) requestClient {
	client, _ := ctx.Value(requestClientKey{}).(requestClient)
	return client
}

func (c requestClient) uiPlatform(query string) string {
	return cmp.Or(extwire.UIPlatform(query), extwire.UIPlatform(c.Platform))
}

// parseRequestClient adapts the shared bounded token parser to the hub identity.
func parseRequestClient(value string) requestClient {
	platform, version := compat.ParseClientToken(value)
	return requestClient{Platform: platform, Version: version}
}
