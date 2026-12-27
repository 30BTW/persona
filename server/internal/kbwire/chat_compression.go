package kbwire

// ChatDigest is the derived content a chat compressor can propose for a window.
type ChatDigest struct {
	Summary    string               `json:"summary"`
	OneLine    string               `json:"one_line"`
	Importance string               `json:"importance"`
	Relevance  int                  `json:"relevance"`
	Tags       []string             `json:"tags"`
	Projects   []ChatProjectMention `json:"projects"`
	People     []ChatPersonNote     `json:"people"`
}

type ChatProjectMention struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Aliases []string `json:"aliases"`
	Update  string   `json:"update"`
	MyRole  string   `json:"my_role"`
}

type ChatPersonNote struct {
	Name string `json:"name"`
	Note string `json:"note"`
}
