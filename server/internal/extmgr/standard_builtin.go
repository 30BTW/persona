package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type SeedImporter func(context.Context, pgx.Tx, extension.Record, *storage.Seed) (bool, error)

func BuiltinSeed(marker string, importer SeedImporter, retire func(context.Context, pgx.Tx) error) extension.BuiltinBootstrap {
	return func(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error) error {
		database, ok := store.(*db.DB)
		if !ok {
			return storage.ErrUnavailable
		}
		return database.BootstrapBuiltin(ctx, row, marker, func(tx pgx.Tx) (bool, json.RawMessage, error) {
			seed := storage.NewSeed(row.Granted.Storage)
			enabled, err := importer(ctx, tx, row, seed)
			if err == nil && enabled {
				err = checkEnable()
			}
			if err != nil {
				return false, nil, err
			}
			data, err := seed.Encode()
			return enabled, data, err
		}, retire)
	}
}

func (h *Manager) addStandardBuiltins(reg *extension.Registry) {
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if err := h.addStandardBuiltin(reg, desc); err != nil {
			h.logf("standard extension %s: %v", desc.Subcommand, err)
		}
	}
}

func (h *Manager) addStandardBuiltin(reg *extension.Registry, desc builtinext.StandardExtension) error {
	manifest, err := extension.Parse(desc.Manifest)
	if err != nil {
		return err
	}
	off := builtinext.ProgramOff(h.modules(), desc.Subcommand)
	if off && manifest.ID != githubwire.ID && manifest.ID != mailID {
		reg.HoldModule(manifest.ID, true)
		return nil
	}
	if manifest.Runtime == nil || manifest.Runtime.IsDeno() || len(manifest.Runtime.Args) != 0 {
		return errors.New("standard built-ins require a process runtime with no command-line arguments")
	}
	translations := extension.Translations{}
	for _, lang := range i18n.Langs {
		if raw, exists := desc.Locales[string(lang)]; exists {
			translation, err := extension.ParseTranslation(raw)
			if err != nil {
				return fmt.Errorf("%s/%s.json: %w", extension.L10nDir, lang, err)
			}
			translations[lang] = translation
		}
	}
	manifest.Runtime.Command = extension.Command{Path: "personad"}
	manifest.Runtime.Args = []string{desc.Subcommand}
	if manifest.ID == imessageExtensionID {
		err = addIMessageBuiltin(reg, manifest)
	} else {
		err = reg.AddStandardBuiltin(manifest, desc.EnabledByDefault, translations)
	}
	if err != nil {
		return err
	}
	if !desc.DisableBuiltinHandoff {
		reg.AllowBuiltinHandoff(manifest.ID)
	}
	// The connector switch supports live enablement, even after starting off.
	if off {
		reg.HoldModule(manifest.ID, true)
	}
	return nil
}
