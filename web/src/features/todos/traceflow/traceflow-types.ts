/**
 * Local PR-T2 view of the PR-T1 journey graph contract.
 * Keep these field names aligned with assistantwire until the shared generated types replace this file.
 */
export interface TodoJourneyNode {
  id: string;
  kind: string;
  label: string;
  status?: string;
  deep_link?: string;
}

export interface TodoJourneyEdge {
  from: string;
  to: string;
  relation: string;
}

export interface TodoJourneyGraph {
  // Go's omitempty can omit empty arrays and false on the wire.
  nodes?: TodoJourneyNode[];
  edges?: TodoJourneyEdge[];
  truncated?: boolean;
}
