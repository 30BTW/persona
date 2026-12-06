package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Filling secrets into a page in the browser (docs/extensions/secret-providers.md "Filling a page in the browser",
// #20352): the extensions' browser_run reads the references, checks each item's websites against the page and asks
// here (extmgr browser_secrets.go, Options.SecretFillReady and ApproveSecretFill). The approval is the hand-off card's,
// under the reserved proto.SecretHandoffTool with the same gate (only an approval the hub relayed with the device it
// vouched for counts) and the same rule for Always: it spares the card only in a turn the user sent themselves.

// SecretFillReady is why machine cannot take a browser fill now, nil when it can: the hub vouches for who approves
// hand-off cards, this manager connects the computer, and its node announced browser_secret_fill (a resident one).
func (s *Service) SecretFillReady(ctx context.Context, machine string) error {
	if !s.hello(ctx).SecretHandoffGate {
		return errors.New("the hub is older than secret hand-offs (it does not check who approves them): update the hub first")
	}
	nodes, _ := s.physicalDevices().(nodeAnnouncer)
	if s.devs == nil || !s.devs.Has(machine) || nodes == nil {
		return fmt.Errorf("%s is not connected by this manager: secrets are filled only on its own computers", machine)
	}
	if !nodes.NodeAnnounced(machine, nodeproto.BrowserSecretFill) {
		return s.secretNodeMissing(ctx, machine, nodes, "filled")
	}
	return nil
}

// secretNodeMissing is why machine's node did not announce what a secret needs (only a resident node keeps the values
// hidden from one call and connection to the next), with what fixes it: the computer is offline; the hub's connection
// has not reached its resident node yet (nodeproto.ResidentPending: it moves there by itself); it has no resident node;
// or that is older. done is what is not done there ("filled", "handed to an Agent"). For the model to relay.
func (s *Service) secretNodeMissing(ctx context.Context, machine string, nodes nodeAnnouncer, done string) error {
	d, known := s.device(ctx, machine)
	name := cmp.Or(d.Name, machine)
	switch {
	case !known || !d.Reachable:
		return fmt.Errorf("%s is not connected right now, so no secret can be %s there: try again once it is back online", name, done)
	case nodes.NodeAnnounced(machine, nodeproto.ResidentPending):
		return fmt.Errorf("%s has a resident node (Persona Link's) the hub's connection has not reached yet, so no secret can be %s "+
			"there now. Nothing needs installing: the connection moves to it by itself once it runs and nothing there is busy (on "+
			"a Mac it runs once someone has signed in to the desktop since the Mac started). Try again in a minute", name, done)
	case !nodes.NodeAnnounced(machine, nodeproto.NodeResume):
		return fmt.Errorf("%s has no resident node, so no secret can be %s there: the hub starts its node over ssh for each "+
			"connection, and only a resident node (Persona Link's) keeps the values hidden after the call. To fix it, install "+
			"Persona Link on %s (on a Mac the hub reaches over ssh, its resident node is enough: scripts/deploy/node-launchd.sh "+
			"install, run on that Mac), then reconnect it on the Machines page", name, done, name)
	}
	return fmt.Errorf("%s runs a Persona Link older than this, so no secret can be %s there: update Persona on it (the "+
		"Machines page offers the update), then try again", name, done)
}

// secretFillFact is machines_list's secret_fill for d: true, false with why (secretNodeMissing's cases), unknown offline.
func (s *Service) secretFillFact(d Device) machineFact {
	nodes, _ := s.physicalDevices().(nodeAnnouncer)
	switch {
	case !d.Reachable:
		return unknown("connection_not_available")
	case s.devs == nil || nodes == nil || !s.devs.Has(d.ID):
		return machineFact{Value: false, Reason: "not_connected_by_this_manager"}
	case nodes.NodeAnnounced(d.ID, nodeproto.BrowserSecretFill):
		return known(true)
	case nodes.NodeAnnounced(d.ID, nodeproto.ResidentPending):
		return machineFact{Value: false, Reason: "resident_node_not_reached_yet"}
	case !nodes.NodeAnnounced(d.ID, nodeproto.NodeResume):
		return machineFact{Value: false, Reason: "no_resident_node_install_persona_link"}
	}
	return machineFact{Value: false, Reason: "persona_link_older_than_secret_fill"}
}

// ApproveSecretFill has filling items (scheme://vault/item) into a page of site (or an app, site app://<bundle id>,
// card.App its name) on machine approved: by Always rules
// that cover every item, in a turn the user sent themselves, else on the hand-off card in conversation session on
// convMachine. approvedBy is "rule" or "device:<id>"; "" when it was not approved, with the tool's answer saying why.
func (s *Service) ApproveSecretFill(ctx context.Context, convMachine, session, machine, site string, items []string,
	card proto.SecretHandoffInput) (approvedBy, answer string, err error) {
	hs := s.handoffSecrets()
	if hs == nil || len(items) == 0 || len(card.Variables) == 0 {
		return "", "", errors.New("this manager has no secret providers")
	}
	if s.handoffUserTurn(ctx, convMachine, session) && // a turn the user sent, and Always rules that cover every item
		!slices.ContainsFunc(items, func(it string) bool { return !hs.FillRuleCovers(ctx, it, site, machine) }) {
		return "rule", "", nil
	}
	l := s.lang(ctx)
	// a page's card names its site's host; an app's (computer_run, site app://<bundle id>) the app's name
	words := i18n.Args{"count": len(card.Variables), "site": strings.TrimPrefix(site, "https://"), "app": card.App, "machine": card.MachineName}
	title, summary, always := "assistant-secret_fill.title", "assistant-secret_fill.summary", "assistant-secret_fill.always"
	if card.App != "" {
		title, summary, always = "assistant-secret_fill.title_app", "assistant-secret_fill.summary_app", "assistant-secret_fill.always_app"
	}
	raw, _ := json.Marshal(card)
	now := time.Now().UTC()
	expires := now.Add(ownerCardMaxWait)
	ix := proto.Interaction{ID: "ix_" + randomHex(6), MachineID: convMachine, SessionID: session, SessionTitle: "Persona",
		Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool, ToolInput: raw, ToolTitle: i18n.T(l, title),
		Summary: i18n.T(l, summary, words), AlwaysLabel: i18n.T(l, always, words),
		CreatedAt: now, ExpiresAt: expires, SeenTTLSeconds: secondsCeil(handoffCardWait)}
	r, err := s.ask(withCard(ctx, cardSecretForm), ix)
	claim, vouched := s.takeHandoffClaim(ix.ID)
	push, pushed := s.takeHandoffPush(ix.ID)
	if err != nil {
		return "", "", err
	}
	const nothing = " Nothing was filled."
	switch {
	case vouched:
	case r.Dismiss && (r.Outcome() == proto.OutcomeExpired || !time.Now().Before(expires.Add(-time.Second))):
		return "", strings.Replace(handoffExpiredMessage(time.Since(now), push, pushed), "hand-off card", "fill card", 1) + nothing, nil
	case proto.SecretHandoffApproves(r): // not through the hub's gate: refused, as the hub would
		return "", "The fill was not approved on iPhone or the web." + nothing, nil
	default:
		return "", "The user declined filling these secrets. Do not retry unless they ask." + nothing, nil
	}
	approvedBy = "device:" + claim.approver.DeviceID
	if claim.r.Always {
		var rules []extmgr.HandoffRule
		for _, it := range items {
			if prov, ok := hs.SecretProviderOf(it); ok {
				rules = append(rules, extmgr.FillRules([]string{it}, site, machine, prov.Extension, approvedBy, now)...)
			}
		}
		if err := hs.AddHandoffRules(context.WithoutCancel(ctx), rules); err != nil {
			s.logf("assistant: fill card %s: its Always was not kept: %v", ix.ID, err)
		}
	}
	return approvedBy, "", nil
}
