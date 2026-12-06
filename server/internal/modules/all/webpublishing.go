//go:build !persona_without_web_publishing && !persona_core_only

package all

import webpublishing "github.com/nwverse/persona/server/internal/modules/web-publishing"

func init() { modules = append(modules, webpublishing.Module{}) }
