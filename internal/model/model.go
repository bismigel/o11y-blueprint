package model

// Strict gap lifecycle states.
const (
	StatusOpen            = "open"
	StatusAgentInProgress = "agent_in_progress"
	StatusNeedsHuman      = "needs_human"
	StatusImplemented     = "implemented"
	StatusResolved        = "resolved"
	StatusRegression      = "regression"
)

type BlindPath struct {
	JourneyID   string   `json:"journey_id"`
	JourneyName string   `json:"journey_name"`
	Nodes       []string `json:"nodes"`
	HopCount    int      `json:"hop_count"`
	Reason      string   `json:"reason"`
}

type Blueprint struct {
	Project              string         `json:"project"`
	RepoPath             string         `json:"repo_path,omitempty"`
	GeneratedAt          string         `json:"generated_at"`
	OTelCollectors       []string       `json:"otel_collectors,omitempty"`
	Journeys             []Journey      `json:"journeys"`
	Nodes                []Node         `json:"nodes"`
	Edges                []Edge         `json:"edges"`
	Gaps                 []Gap          `json:"gaps"`
	Score                ScoreSummary   `json:"score"`
	SPOFs                []string       `json:"spofs,omitempty"`
	BlindPaths           []BlindPath    `json:"blind_paths,omitempty"`
	JourneyDetectability map[string]int `json:"journey_detectability,omitempty"`
}

type Journey struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Entrypoint string   `json:"entrypoint,omitempty"`
	Steps      []string `json:"steps"`
	Hops       []Hop    `json:"hops"`
}

type Hop struct {
	Index           int      `json:"index"`
	From            string   `json:"from"`
	To              string   `json:"to"`
	Layer           string   `json:"layer"` // app | network | infra
	Protocol        string   `json:"protocol,omitempty"`
	Kind            string   `json:"kind,omitempty"`
	TLS             string   `json:"tls,omitempty"`
	TracePropagated bool     `json:"trace_propagated,omitempty"`
	BackingInfra    []string `json:"backing_infra,omitempty"`
	NetworkHops     []string `json:"network_hops,omitempty"`
	Evidence        string   `json:"evidence,omitempty"`
}

type Observability struct {
	// App signals
	REDMetrics     bool `json:"red_metrics,omitempty"`
	TraceEnabled   bool `json:"trace_enabled,omitempty"`
	LogCorrelation bool `json:"log_correlation,omitempty"`

	// Infra signals
	ReadinessProbe bool `json:"readiness_probe,omitempty"`
	LivenessProbe  bool `json:"liveness_probe,omitempty"`
	ResourceLimits bool `json:"resource_limits,omitempty"`
	InfraMetrics   bool `json:"infra_metrics,omitempty"`
	OTelWired      bool `json:"otel_wired,omitempty"`
	ScrapeTarget   bool `json:"scrape_target,omitempty"`

	// Network signals
	LatencyMetrics bool `json:"latency_metrics,omitempty"`
	ErrorMetrics   bool `json:"error_metrics,omitempty"`
	DNSVisibility  bool `json:"dns_visibility,omitempty"`
	TLSVisibility  bool `json:"tls_visibility,omitempty"`

	Evidence map[string]string `json:"evidence,omitempty"`
}

type Identity struct {
	Name      string            `json:"name,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Images    []string          `json:"images,omitempty"`
	Selectors map[string]string `json:"selectors,omitempty"`
	Hosts     []string          `json:"hosts,omitempty"`
	Backends  []string          `json:"backends,omitempty"`
}

type Node struct {
	ID                  string        `json:"id"`
	Layer               string        `json:"layer"` // app | infra | network
	Label               string        `json:"label"`
	Service             string        `json:"service,omitempty"`
	Kind                string        `json:"kind,omitempty"`         // express, go-http, deployment, statefulset, host, node, ingress, service, ...
	Platform            string        `json:"platform,omitempty"`     // kubernetes, compose, terraform, nixos, ansible, external
	RuntimeType         string        `json:"runtime_type,omitempty"` // workload, datastore, host, container, external, collector
	Namespace           string        `json:"namespace,omitempty"`
	IP                  string        `json:"ip,omitempty"`
	Ports               []int         `json:"ports,omitempty"`
	HostPlacement       string        `json:"host_placement,omitempty"`
	RunsOn              []string      `json:"runs_on,omitempty"`
	SourceFiles         []string      `json:"source_files,omitempty"`
	DiscoveredInRuntime bool          `json:"discovered_in_runtime,omitempty"`
	ScrapeStatus        string        `json:"scrape_status,omitempty"` // up | down | missing
	BlastRadius         int           `json:"blast_radius,omitempty"`
	UpstreamJourneys    []string      `json:"upstream_journeys,omitempty"`
	Centrality          float64       `json:"centrality,omitempty"`
	SPOF                bool          `json:"spof,omitempty"`
	Identity            *Identity     `json:"identity,omitempty"`
	Obs                 Observability `json:"obs"`
}

type Edge struct {
	ID              string        `json:"id"`
	Layer           string        `json:"layer"` // app | infra | network
	From            string        `json:"from"`
	To              string        `json:"to"`
	Protocol        string        `json:"protocol,omitempty"`
	Relation        string        `json:"relation,omitempty"` // calls | runs_on | routes_to | exposed_by | host_flow
	TLS             string        `json:"tls,omitempty"`      // yes | no | unknown
	TracePropagated bool          `json:"trace_propagated,omitempty"`
	TargetURL       string        `json:"target_url,omitempty"`
	Evidence        string        `json:"evidence,omitempty"`
	Obs             Observability `json:"obs"`
}

type Recommendation struct {
	TargetTeam  string `json:"target_team"`
	Impact      string `json:"impact"`
	ExactAction string `json:"exact_action"`
}

type Receipt struct {
	GapID          string `json:"gap_id,omitempty"`
	Method         string `json:"method"` // k8s-dump | prom-snapshot | prom-live | http-probe | tls-check
	CheckedAt      string `json:"checked_at"`
	Target         string `json:"target"`
	Status         string `json:"status"` // pass | fail | unknown
	EvidenceOutput string `json:"evidence_output"`
}

type Gap struct {
	ID             string          `json:"id"` // e.g. app:checkout-api:red_metrics
	Layer          string          `json:"layer"`
	TargetID       string          `json:"target_id"`
	JourneyID      string          `json:"journey_id,omitempty"`
	RuleID         string          `json:"rule_id"`
	Priority       string          `json:"priority,omitempty"` // P0 | P1 | P2
	QuickWin       bool            `json:"quick_win,omitempty"`
	ImpactScore    float64         `json:"impact_score,omitempty"`
	Severity       string          `json:"severity"` // critical | high | medium
	Title          string          `json:"title"`
	Status         string          `json:"status"`
	PRURL          string          `json:"pr_url,omitempty"`
	EvidenceFile   string          `json:"evidence_file,omitempty"`
	TargetURL      string          `json:"target_url,omitempty"`
	Recommendation *Recommendation `json:"recommendation,omitempty"`
	Receipt        *Receipt        `json:"verification_receipt,omitempty"`
	UpdatedAt      string          `json:"updated_at"`
}

type ScoreSummary struct {
	Overall           int `json:"overall"`
	App               int `json:"app"`
	Infra             int `json:"infra"`
	Network           int `json:"network"`
	TotalChecks       int `json:"total_checks"`
	ResolvedChecks    int `json:"resolved_checks"`
	ImplementedChecks int `json:"implemented_checks"`
	OpenGaps          int `json:"open_gaps"`
	NeedsHumanGaps    int `json:"needs_human_gaps"`
}

type Snapshot struct {
	ID        int64  `json:"id"`
	CreatedAt string `json:"created_at"`
	Overall   int    `json:"overall"`
	App       int    `json:"app"`
	Infra     int    `json:"infra"`
	Network   int    `json:"network"`
}

type ProjectSource struct {
	ID        int64  `json:"id"`
	ProjectID string `json:"project_id"`
	Role      string `json:"role"` // app | gitops | infra | k8s_dump | prom_targets
	Path      string `json:"path"`
	CreatedAt string `json:"created_at"`
}

type Project struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	ContextNotes string          `json:"context_notes"`
	Sources      []ProjectSource `json:"sources"`
	UpdatedAt    string          `json:"updated_at"`
}

type ChatAction struct {
	Type           string          `json:"type"` // add_source | remove_source | update_notes | append_notes | set_target_stack | set_runtime_config | upsert_journey | delete_journey | upsert_node | delete_node | upsert_edge | delete_edge | set_placement | upsert_gap | set_needs_human | trigger_probe | trigger_verify | trigger_fix
	Role           string          `json:"role,omitempty"`
	Path           string          `json:"path,omitempty"`
	Notes          string          `json:"notes,omitempty"`
	TargetStack    string          `json:"target_stack,omitempty"`
	K8sNamespace      string            `json:"k8s_namespace,omitempty"`
	PromURL           string            `json:"prom_url,omitempty"`
	LogsURL           string            `json:"logs_url,omitempty"`
	TracesURL         string            `json:"traces_url,omitempty"`
	AlertsURL         string            `json:"alerts_url,omitempty"`
	GrafanaURL        string            `json:"grafana_url,omitempty"`
	GrafanaDashboards map[string]string `json:"grafana_dashboards,omitempty"`
	DatadogSite       string            `json:"datadog_site,omitempty"`
	Journey        *Journey        `json:"journey,omitempty"`
	JourneyID      string          `json:"journey_id,omitempty"`
	Node           *Node           `json:"node,omitempty"`
	NodeID         string          `json:"node_id,omitempty"`
	Edge           *Edge           `json:"edge,omitempty"`
	EdgeID         string          `json:"edge_id,omitempty"`
	Gap            *Gap            `json:"gap,omitempty"`
	Recommendation *Recommendation `json:"recommendation,omitempty"`
	Host           string          `json:"host,omitempty"`
	GapID          string          `json:"gap_id,omitempty"`
	DeepPi         bool            `json:"deep_pi,omitempty"`
}

type ChatMessage struct {
	ID        int64        `json:"id"`
	ProjectID string       `json:"project_id"`
	Role      string       `json:"role"` // user | assistant
	Content   string       `json:"content"`
	Actions   []ChatAction `json:"actions,omitempty"`
	CreatedAt string       `json:"created_at"`
}
