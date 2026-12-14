package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var ErrGmailUnauthorized = errors.New("gmail api: HTTP 401")

func GmailAPI(ctx context.Context, client *http.Client, base, token, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := sendDirect(client, req)
	if err != nil {
		return fmt.Errorf("gmail api: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("gmail api: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrGmailUnauthorized
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("gmail api: HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// gmailAPICheck stands in for the SMTP check of OAuth Gmail accounts: the token works for the Gmail API
// and belongs to the account's address.
func GmailCheck(ctx context.Context, client *http.Client, base, token, email string) error {
	var p struct {
		EmailAddress string `json:"emailAddress"`
	}
	if err := GmailAPI(ctx, client, base, token, http.MethodGet, "/gmail/v1/users/me/profile", nil, &p); err != nil {
		return err
	}
	if !strings.EqualFold(p.EmailAddress, email) {
		return errors.New("gmail api: token belongs to a different account")
	}
	return nil
}
