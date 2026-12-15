package memorylab

import "github.com/nwverse/persona/server/internal/assistant/memorycontrols"

const (
	// EnvMemoryLab is the master switch for all memorylab experiments.
	EnvMemoryLab = "PERSONA_MEMORYLAB"
	// EnvMemoryLabEval is the switch for the memory quality replay report.
	EnvMemoryLabEval = "PERSONA_MEMORYLAB_EVAL"
)

// Config holds the experiment gates. Its zero value disables every experiment.
type Config struct {
	memoryLab bool
	eval      bool
}

// ConfigFromEnv reads the gates without consulting any other configuration.
// Only the exact value "1" enables a gate; missing and malformed values are off.
func ConfigFromEnv(getenv func(string) string) Config {
	if getenv == nil {
		return Config{}
	}
	return Config{
		memoryLab: getenv(EnvMemoryLab) == "1",
		eval:      getenv(EnvMemoryLabEval) == "1",
	}
}

// EvalEnabled resolves the saved owner control, or both legacy gates when no control document is saved.
func (c Config) EvalEnabled() bool {
	return memorycontrols.QualityReportEnabled(c.memoryLab && c.eval)
}
