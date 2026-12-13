package taskapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type personalTodoSnapshot struct {
	ID                    modapi.PersonalTodoID
	Title, Notes          string
	OwnerRequested        bool
	OwnerPriorityOverride bool
	AlreadyTask           bool
	Receipts              []modapi.PersonalTodoMaterialReceipt
}

func (source personalTodoSnapshot) revision() (string, error) {
	raw, err := json.Marshal(source)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v1:%x", sha256.Sum256(raw)), nil
}

func (source personalTodoSnapshot) newTask(candidate db.TodoRow) db.TodoRow {
	return db.TodoRow{
		ID: candidate.ID, ItemType: db.ItemTypeTask, Title: source.Title, Notes: source.Notes,
		OwnerRequested: source.OwnerRequested, OwnerPriorityOverride: source.OwnerPriorityOverride,
		Origin: candidate.Origin, Quiet: candidate.Quiet, DirectionID: candidate.DirectionID, DirectionStored: candidate.DirectionStored,
		CreatedAt: candidate.CreatedAt, UpdatedAt: candidate.UpdatedAt,
	}
}

func readPersonalTodoSnapshot(ctx context.Context, tx pgx.Tx, id modapi.PersonalTodoID) (personalTodoSnapshot, error) {
	row, err := db.LockTodoTx(ctx, tx, string(id))
	if err != nil {
		return personalTodoSnapshot{}, err
	}
	raw, err := db.PersonalTodoMaterialReceiptsTx(ctx, tx, row.ID)
	if err != nil {
		return personalTodoSnapshot{}, err
	}
	work, err := todoExecutionIDs(ctx, tx, []string{row.ID})
	if err != nil {
		return personalTodoSnapshot{}, err
	}
	class := ClassifyTodo(*row, raw != nil, work[row.ID])
	if !class.HasPersonal() {
		return personalTodoSnapshot{}, modapi.ErrPersonalTodoNotFound
	}
	receipts, err := PersonalTodoMaterials(row.Title, row.Notes, raw)
	return personalTodoSnapshot{ID: id, Title: row.Title, Notes: row.Notes, OwnerRequested: row.OwnerRequested,
		OwnerPriorityOverride: row.OwnerPriorityOverride, AlreadyTask: class.HasTask(), Receipts: receipts}, err
}

func DelegatePersonalTodo(ctx context.Context, tx pgx.Tx, id modapi.PersonalTodoID, task *db.TodoRow) (modapi.PersonalTodoDelegation, bool, error) {
	source, err := readPersonalTodoSnapshot(ctx, tx, id)
	if err != nil {
		return modapi.PersonalTodoDelegation{}, false, err
	}
	return source.delegate(ctx, tx, task)
}

func (source personalTodoSnapshot) delegate(ctx context.Context, tx pgx.Tx, task *db.TodoRow) (modapi.PersonalTodoDelegation, bool, error) {
	var result modapi.PersonalTodoDelegation
	ref := string(source.ID)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, db.PersonalTodoLinkKind+":"+ref); err != nil {
		return result, false, err
	}
	links := db.TaskLinksTx(tx)
	role := db.TaskLinkReference()
	previous, err := links.ListForExternalRef(ctx, db.PersonalTodoLinkKind, ref, &role)
	if err != nil {
		return result, false, err
	}
	var link db.TaskLinkRow
	for _, existing := range previous {
		link = existing
		if existing.TaskID != ref {
			break
		}
	}
	result.TaskID = assistantwire.TaskID(ref)
	if source.AlreadyTask && link.ID == "" && len(source.Receipts) == 0 {
		return result, false, nil
	}
	changed, receipts, err := source.linkMaterials(&link)
	if err != nil {
		return result, false, err
	}
	result.MaterialReceipts = receipts
	if link.ID != "" && (link.TaskID != ref || source.AlreadyTask) {
		result.TaskID = assistantwire.TaskID(link.TaskID)
		if changed {
			_, err = links.UpdateLink(ctx, link.TaskID, link.ID, link.TaskLinkAttributes, time.Now().UTC())
		}
		return result, false, err
	}
	if !source.AlreadyTask {
		if task.ID == "" {
			return result, false, modapi.ErrPersonalTodoConflict
		}
		*task = source.newTask(*task)
		if err := db.CreateTodoTx(ctx, tx, *task); err != nil {
			return result, false, err
		}
		if link.ID != "" {
			if err := links.DeleteLink(ctx, ref, link.ID); err != nil {
				return result, false, err
			}
		}
		result.TaskID = assistantwire.TaskID(task.ID)
	}
	now := time.Now().UTC()
	_, err = links.CreateLink(ctx, db.TaskLinkRow{
		ID: "link_" + randomTaskID(), TaskID: result.TaskID.String(), Kind: db.PersonalTodoLinkKind, ExternalRef: ref,
		TaskLinkAttributes: db.TaskLinkAttributes{Role: role, MetaJSON: link.MetaJSON}, CreatedAt: now, UpdatedAt: now,
	})
	return result, !source.AlreadyTask && err == nil, err
}
