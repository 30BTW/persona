package github

import (
	"cmp"
	"context"
	"net/url"
	"strings"
)

// An inbox row's picture (#10931, docs/assistant/inbox.md "Connector: GitHub"). A pull request or an issue has none of
// its own, so the row answers who is waiting on the user there: the newest move by someone other than the user
// (a comment, a review, a comment on a line, else opening the thread). When every move is the user's own, it shows
// the repository owner's picture (the organisation's or the person's); so does a CI failure (GitHub Actions). The ref
// is the conversation page's ("avatar:<login>:<version>"), and Media serves it whether or not that page was read.

// rowAvatar is a PR's or an issue's row picture: moves are its comments and reviews, oldest first, author opened it,
// n is its notification and me the account in use.
func (c *Connector) rowAvatar(ctx context.Context, moves []move, author user, n notification, me string) string {
	for i := len(moves) - 1; i >= 0; i-- {
		if by := moves[i].by; someoneElse(by.Login, me) {
			if ref := c.avatarRef(ctx, by.Login, by.AvatarURL); ref != "" {
				return ref
			}
		}
	}
	if someoneElse(author.Login, me) {
		if ref := c.avatarRef(ctx, author.Login, author.AvatarURL); ref != "" {
			return ref
		}
	}
	return c.ownerAvatar(ctx, n)
}

// ownerAvatar is the picture of n's repository owner, "" when GitHub named none.
func (c *Connector) ownerAvatar(ctx context.Context, n notification) string {
	o := n.Repository.Owner
	return c.avatarRef(ctx, o.Login, o.AvatarURL)
}

// someoneElse: login is a person (or an app), not the user's own account. A deleted account has no login.
func someoneElse(login, me string) bool {
	return login != "" && !strings.EqualFold(login, me)
}

// avatarRef is login's avatar as a media ref ("avatar:<login>:<version>", the version GitHub's avatar address
// carries), "" without a login or an address. The address is kept for Media under ctx's bound account epoch;
// one it does not know (the hub started or switched accounts since) it asks GitHub for by the login.
func (c *Connector) avatarRef(ctx context.Context, login, address string) string {
	if login == "" || address == "" {
		return ""
	}
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	if ctx != nil {
		if epoch, bound := boundEpoch(ctx); bound {
			c.etags.putAvatar(epoch, login, address)
		}
	}
	return "avatar:" + login + ":" + cmp.Or(u.Query().Get("v"), "1")
}
