//go:build !persona_without_second_opinion && !persona_core_only

package all

import secondopinion "github.com/nwverse/persona/server/internal/modules/second-opinion"

func init() { modules = append(modules, secondopinion.Module{}) }
