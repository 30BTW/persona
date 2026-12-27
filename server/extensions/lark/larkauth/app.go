package larkauth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/extensions/lark/larkauth/internal/wire"
)

// What the app itself asks for with its secret.
const (
	tenantTokenPath = "/open-apis/auth/v3/tenant_access_token/internal"
	endpointPath    = "/callback/ws/endpoint"
)

// TenantToken is the app's tenant access token and its lifetime in seconds.
func (u *Client) TenantToken(ctx context.Context) (token string, expiresIn int64, err error) {
	var out struct {
		Code   int    `json:"code"`
		Token  string `json:"tenant_access_token"`
		Expire int64  `json:"expire"`
	}
	status, h, err := u.postApp(ctx, "tenant token", tenantTokenPath, map[string]string{
		"app_id": string(u.app.AppID), "app_secret": u.app.AppSecret}, &out)
	if err != nil {
		return "", 0, err
	}
	if status/100 != 2 || out.Code != 0 || out.Token == "" {
		return "", 0, u.statusError("tenant token", status, h, out.Code)
	}
	return out.Token, out.Expire, nil
}

// Endpoint is where the app's event long connection is opened.
func (u *Client) Endpoint(ctx context.Context) (Endpoint, error) {
	var out struct {
		Code int      `json:"code"`
		Data Endpoint `json:"data"`
	}
	status, h, err := u.postApp(ctx, "endpoint", endpointPath, map[string]string{
		"AppID": string(u.app.AppID), "AppSecret": u.app.AppSecret}, &out)
	if err != nil {
		return Endpoint{}, err
	}
	if status/100 != 2 || out.Code != 0 || out.Data.URL == "" {
		return Endpoint{}, u.statusError("endpoint", status, h, out.Code)
	}
	return out.Data, nil
}

func (u *Client) postApp(ctx context.Context, op, path string, body map[string]string, out any) (int, http.Header, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.app.Open+path, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, &Error{Kind: wire.ErrKindOther, Op: op, Msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return u.do(req, op, out)
}
