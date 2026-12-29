package assistantwire

// CapabilityHealthTell belongs to the core, including builds without the Health data module.
const CapabilityHealthTell = "health_tell"

// CapabilityPhoneHealth: the owner's Health switch is on, whether or not an extension has claimed Health. The hub lets
// the assistant use the phone's health and workout tools by it and advertises it to clients as a manager-only feature so
// phones offer their Apple Health data source without announcing module.health, which only a claimed extension announces.
const CapabilityPhoneHealth = "phone_health"

const (
	HealthTellReceived  = "received"
	HealthTellDelivered = "delivered"
	HealthTellFailed    = "failed"
)

type HealthTell struct {
	ClientID string `json:"client_id"`
	Text     string `json:"text"`
}

type HealthTellReceipt struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

func init() {
	Routes = append(Routes, "POST /api/v1/assistant/health/tell")
}
