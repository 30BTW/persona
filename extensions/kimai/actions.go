package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

type createArgs struct {
	ProjectID   int64  `json:"project_id"`
	ActivityID  int64  `json:"activity_id"`
	Begin       string `json:"begin"`
	End         string `json:"end,omitempty"`
	Description string `json:"description,omitempty"`
}

var createArgKeys = []string{"project_id", "activity_id", "begin", "end", "description"}
var stopArgKeys = []string{"timesheet_id"}

func (in createArgs) validate() error {
	if in.ProjectID <= 0 || in.ActivityID <= 0 || len([]rune(in.Description)) > 5000 {
		return errors.New("discovered project/activity IDs and a bounded description are required")
	}
	begin, err := time.Parse(time.RFC3339, in.Begin)
	if err != nil {
		return errors.New("begin must be an RFC3339 timestamp with a timezone")
	}
	if in.End != "" {
		end, err := time.Parse(time.RFC3339, in.End)
		if err != nil || end.Before(begin) {
			return errors.New("end must be an RFC3339 timestamp not before begin")
		}
	}
	if strings.ContainsFunc(in.Description, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return errors.New("description contains unsupported control characters")
	}
	return nil
}

func decodeCreateArgs(raw json.RawMessage) (createArgs, error) {
	var in createArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, createArgKeys...); err != nil {
		return createArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if err := in.validate(); err != nil {
		return createArgs{}, err
	}
	return in, nil
}

type stopArgs struct {
	TimesheetID int64 `json:"timesheet_id"`
}

func decodeStopArgs(raw json.RawMessage) (stopArgs, error) {
	var in stopArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, true, stopArgKeys...); err != nil {
		return stopArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if in.TimesheetID <= 0 {
		return stopArgs{}, errors.New("timesheet ID must be positive")
	}
	return in, nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "kimai_create_timesheet":
		in, err := decodeCreateArgs(raw)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Create Kimai time entry\nProject: %d\nActivity: %d\nBegin: %s", in.ProjectID, in.ActivityID, in.Begin)
		if in.End == "" {
			summary += "\nEnd: running timer"
		} else {
			summary += "\nEnd: " + in.End
		}
		if in.Description != "" {
			summary += "\nDescription: " + in.Description
		}
	case "kimai_stop_timesheet":
		in, err := decodeStopArgs(raw)
		if err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Stop Kimai timer #%d", in.TimesheetID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	c, hub, receipts := a.snapshot()
	if c == nil || c.token == "" {
		return nil, errors.New("Kimai API token is not configured")
	}
	if receipts == nil {
		// Never substitute a throwaway store: it would break per-request id
		// idempotency and single-flight.
		return nil, errStoreUnavailable
	}

	var key string
	var fn func(context.Context) (string, error)
	switch name {
	case "kimai_create_timesheet":
		in, err := decodeCreateArgs(raw)
		if err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(in)
		key = name + ":" + string(keyData)
		fn = func(writeCtx context.Context) (string, error) {
			begin, end, err := c.localTimes(writeCtx, in.Begin, in.End)
			if err != nil {
				// The read-only timezone lookup happens before any POST, so this
				// is a pre-write failure: release the request id instead of
				// leaving an unknown-outcome pending receipt.
				return "", asPreWriteErr(err)
			}
			item, err := c.createTimesheet(writeCtx, in.ProjectID, in.ActivityID, begin, end, in.Description)
			if err != nil {
				return "", err
			}
			// Record and invalidate only after the remote write succeeded, and
			// inside the leader closure so an early leader cancellation still
			// triggers them exactly once; waiters and replays never run this.
			a.record(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			if item.ID > 0 {
				return fmt.Sprintf("Created Kimai time entry #%d", item.ID), nil
			}
			return "Created Kimai time entry", nil
		}
	case "kimai_stop_timesheet":
		in, err := decodeStopArgs(raw)
		if err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(in)
		key = name + ":" + string(keyData)
		fn = func(writeCtx context.Context) (string, error) {
			if _, err := c.stopTimesheet(writeCtx, in.TimesheetID); err != nil {
				return "", err
			}
			a.record(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Stopped Kimai timer #%d", in.TimesheetID), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}

	text, _, err := receipts.commitCtx(ctx, requestID, key, fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
