package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repository/catalogtools"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The saved catalogue as the repositories' tools read and change it (repository/catalogtools).

func (s *Service) savedRepositoryEntries(ctx context.Context) (int64, []catalogtools.Entry, error) {
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return 0, nil, err
	}
	entries := make([]catalogtools.Entry, 0, len(doc.Repositories))
	for _, b := range doc.Repositories {
		entries = append(entries, catalogtools.Entry{ID: b.ID, Texts: append([]string{b.Name, b.Path, b.Purpose}, b.Aliases...),
			View: func() (json.RawMessage, error) { return json.Marshal(b.view()) }})
	}
	return doc.Revision, entries, nil
}

func (s *Service) proposeRepository(ctx context.Context, raw json.RawMessage) (catalogtools.Proposal, error) {
	var in repositorySaveRequest
	if err := catalogtools.Arguments(raw, &in); err != nil {
		return catalogtools.Proposal{}, err
	}
	b, err := s.repositorySaveBinding(withProviderBudget(ctx), in, "", false)
	if err != nil {
		return catalogtools.Proposal{}, s.repositoryToolError(ctx, err)
	}
	if b.Name == "" {
		b.Name = repositoryPathName(b.Path)
	}
	return catalogtools.Proposal{Identity: b.Identity, ProviderName: b.ProviderName, Name: b.Name, Aliases: b.Aliases, Purpose: b.Purpose,
		CloneURL: b.CloneURL, TaskWorkflow: b.TaskWorkflow, SaveMode: in.SaveMode, AgentCheckURL: b.AgentCheckURL,
		Durable: func(card proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
			return buildRepositoryAddDurable(card.MachineID, card.SessionID, card.ToolName, in, b, card, replacement, denied, unanswered)
		},
		Save: func(ctx context.Context) (string, error) {
			saved, err := s.saveRepository(ctx, "", b)
			if err != nil {
				return "", err
			}
			out, err := json.Marshal(struct {
				repositoryBindingView
				RepoID repository.RepositoryID `json:"repo_id"`
			}{saved.view(), repository.RepositoryID(saved.ID)})
			return string(out), err
		}}, nil
}

func (s *Service) checkNewRepository(ctx context.Context, id repository.Identity) error {
	doc, err := s.repositoryDocument(ctx)
	if err != nil {
		return err
	}
	for _, saved := range doc.Repositories {
		if s.sameCatalogRepository(saved.Identity, id) {
			return repositoryProblem("duplicate")
		}
	}
	return nil
}

func (s *Service) repositoryToolError(ctx context.Context, err error) error {
	code := "store"
	var problem repositoryProblem
	var check *repository.CheckError
	var provider *repository.ProviderError
	if errors.As(err, &problem) {
		code = string(problem)
	} else if errors.As(err, &check) {
		code = check.Code
	} else if errors.As(err, &provider) {
		code = providerCode(provider)
		return fmt.Errorf("repository_%s: %s", code, i18n.T(s.lang(ctx), "assistant-repositories."+providerMessageCode(provider, code), providerArgs(provider)))
	}
	return fmt.Errorf("repository_%s: %s", code, i18n.T(s.lang(ctx), "assistant-repositories."+code))
}
