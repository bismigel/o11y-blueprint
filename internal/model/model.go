package model

// Blueprint is the canonical cross-layer observability model.
type Blueprint struct {
	Version      string                 `json:"version"`
	Project      string                 `json:"project"`
	Mode         string                 `json:"mode,omitempty"`
	GeneratedAt  string                 `json:"generated_at,omitempty"`
	Journeys     []Journey              `json:"journeys"`
	Layers       map[string]*Layer      `json:"layers"`
	Graph        GraphData              `json:"graph"`
	GraphMetrics *GraphMetrics          `json:"graph_metrics,omitempty"`
	Scores       *Scores                `json:"scores,omitempty"`
	Gaps         []Gap                  `json:"gaps"`
	Plan         *Plan                  `json:"plan,omitempty"`
	WorkItems    []WorkItem             `json:"work_items,omitempty"`
	Receipts     map[string]VerificationReceipt `json:"receipts,omitempty"`
	Dismissed    map[string]Dismissal   `json:"dismissed_gaps,omitempty"`
	Sources      *Sources               `json:"sources,omitempty"`
}

type Sources struct {
	AppPath     string   `json:"app_path,omitempty"`
	IaC         []string `json:"iac,omitempty"`
	IaCFiles    int      `json:"iac_files,omitempty"`
	K8sDump     string   `json:"k8s_dump,omitempty"`
	DumpItems   int      `json:"dump_items,omitempty"`
	PromTargets []string `json:"prom_targets,omitempty"`
}

type Journey struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tier        int      `json:"tier"`
	Steps       []string `json:"steps"`
}

type Layer struct {
	Nodes []*Node `json:"nodes"`
	Edges []*Edge `json:"edges"`
}

type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type ContainerInfo struct {
	Name  string `json:"name,omitempty"`
	Image string `json:"image,omitempty"`
}

type Placement struct {
	Label  string `json:"label"`
	Source string `json:"source,omitempty"`
}

type RuntimeInfo struct {
	Type       string          `json:"type"`               // workload | datastore | container | host | template | external
	Platform   string          `json:"platform,omitempty"` // kubernetes | compose | terraform | nixos | ansible | external
	Containers []ContainerInfo `json:"containers,omitempty"`
	Replicas   int             `json:"replicas,omitempty"`
	Source     string          `json:"source,omitempty"`
	Placement  *Placement      `json:"placement,omitempty"`
}

type Identity struct {
	Name      string            `json:"name,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Images    []string          `json:"images,omitempty"`
	Hosts     []string          `json:"hosts,omitempty"`
	Selectors map[string]string `json:"selectors,omitempty"`
	Backends  []string          `json:"backends,omitempty"`
}

type Observability struct {
	// App signals
	Rate            bool `json:"rate,omitempty"`
	Errors          bool `json:"errors,omitempty"`
	Duration        bool `json:"duration,omitempty"`
	Logs            bool `json:"logs,omitempty"`
	Metrics         bool `json:"metrics,omitempty"`
	Tracing         bool `json:"tracing,omitempty"`
	ErrorRateAlert  bool `json:"error_rate,omitempty"`
	LatencyAlert    bool `json:"latency,omitempty"`
	SLODefined      bool `json:"slo_defined,omitempty"`
	RunbookURL      bool `json:"runbook_url,omitempty"`
	CardinalityRisk bool `json:"cardinality_risk,omitempty"`

	// Infra signals
	ReadinessProbe      bool `json:"readiness_probe,omitempty"`
	LivenessProbe       bool `json:"liveness_probe,omitempty"`
	ResourceLimits      bool `json:"resource_limits,omitempty"`
	UseMetrics          bool `json:"use_metrics,omitempty"`
	CPUMetrics          bool `json:"cpu_metrics,omitempty"`
	MemoryMetrics       bool `json:"memory_metrics,omitempty"`
	RestartMetrics      bool `json:"restart_metrics,omitempty"`
	ReplicaMetrics      bool `json:"replica_metrics,omitempty"`
	AvailabilityMetrics bool `json:"availability_metrics,omitempty"`
	FilesystemMetrics   bool `json:"filesystem_metrics,omitempty"`
	ScrapeTarget        bool `json:"scrape_target,omitempty"`

	// Network / Connectivity signals
	ReachabilityMetrics bool `json:"reachability_metrics,omitempty"`
	LatencyMetrics      bool `json:"latency_metrics,omitempty"`
	TLSExpiryAlert      bool `json:"tls_expiry_alert,omitempty"`
	DNSMonitoring       bool `json:"dns_monitoring,omitempty"`

	Evidence map[string]string `json:"evidence,omitempty"`
	Reasons  map[string]string `json:"reasons,omitempty"`
}

type Node struct {
	ID                  string        `json:"id"`
	Layer               string        `json:"layer"`
	Label               string        `json:"label"`
	Description         string        `json:"description,omitempty"`
	Service             string        `json:"service,omitempty"`
	Kind                string        `json:"kind,omitempty"`
	Zone                string        `json:"zone,omitempty"`
	Tier                int           `json:"tier,omitempty"`
	Pos                 Position      `json:"pos"`
	Pinned              bool          `json:"pinned"`
	SourceFiles         []string      `json:"source_files,omitempty"`
	SourceRepo          string        `json:"source_repo,omitempty"`
	RunsOn              []string      `json:"runs_on,omitempty"`
	DiscoveredInRuntime bool          `json:"discovered_in_runtime,omitempty"`
	ScrapeStatus        string        `json:"scrape_status,omitempty"`
	Runtime             *RuntimeInfo  `json:"runtime,omitempty"`
	Identity            *Identity     `json:"identity,omitempty"`
	Obs                 Observability `json:"obs"`
}

type Endpoint struct {
	Scheme string `json:"scheme,omitempty"`
	Host   string `json:"host"`
	Port   int    `json:"port,omitempty"`
}

type Edge struct {
	ID              string            `json:"id"`
	Layer           string            `json:"layer"`
	From            string            `json:"from"`
	To              string            `json:"to"`
	Protocol        string            `json:"protocol,omitempty"`
	Relation        string            `json:"relation,omitempty"` // calls | depends_on | routes_to | routes_via | runs_on | policy_support
	TLS             string            `json:"tls,omitempty"`      // yes | no | unknown
	TracePropagated bool              `json:"trace_propagated,omitempty"`
	NetworkVia      []string          `json:"network_via,omitempty"`
	Endpoint        *Endpoint         `json:"endpoint,omitempty"`
	Obs             Observability     `json:"obs"`
	Evidence        map[string]string `json:"evidence,omitempty"`
}

type GraphData struct {
	Arcs []Arc `json:"arcs"`
}

type Arc struct {
	ID           string            `json:"id"`
	From         string            `json:"from"`
	To           string            `json:"to"`
	RelationType string            `json:"relation_type"`
	Layer        string            `json:"layer"`
	EdgeID       string            `json:"edge_id,omitempty"`
	Evidence     map[string]string `json:"evidence,omitempty"`
}

type NodeMetrics struct {
	BlastRadius      int      `json:"blast_radius"`
	DirectFanIn      int      `json:"direct_fan_in"`
	UpstreamJourneys []string `json:"upstream_journeys"`
	UpstreamNodes    []string `json:"upstream_nodes"`
	SPOF             bool     `json:"spof"`
}

type BlindPathBreak struct {
	TargetID string `json:"target_id"`
	RuleID   string `json:"rule_id"`
	Title    string `json:"title"`
}

type BlindPath struct {
	JourneyID string           `json:"journey_id"`
	Nodes     []string         `json:"nodes"`
	Breaks    []BlindPathBreak `json:"breaks"`
}

type GraphMetrics struct {
	Nodes      map[string]NodeMetrics `json:"nodes"`
	SPOFs      []string               `json:"spofs"`
	BlindPaths []BlindPath            `json:"blind_paths"`
}

type Gap struct {
	ID              string `json:"id"` // e.g. app:checkout-api:slo_defined
	Layer           string `json:"layer"`
	TargetID        string `json:"target_id"`
	RuleID          string `json:"rule_id"`
	Severity        string `json:"severity"` // critical | high | medium | low
	Title           string `json:"title"`
	Description     string `json:"description,omitempty"`
	EvidenceFile    string `json:"evidence_file,omitempty"`
	FixSnippet      string `json:"fix_snippet,omitempty"`
	AcceptanceCheck string `json:"acceptance_check,omitempty"`
	AgentPrompt     string `json:"agent_prompt,omitempty"`
	BlastRadius     int    `json:"blast_radius"`
	PointsGain      int    `json:"points_gain"`
	Phase           int    `json:"phase"`
	Configured      bool   `json:"configured,omitempty"`
	Verified        bool   `json:"verified,omitempty"`
	Dismissed       bool   `json:"dismissed,omitempty"`
}

type PlanTask struct {
	GapID           string `json:"gap_id"`
	Phase           int    `json:"phase"`
	Layer           string `json:"layer"`
	TargetID        string `json:"target_id"`
	RuleID          string `json:"rule_id"`
	Severity        string `json:"severity"`
	Title           string `json:"title"`
	BlastRadius     int    `json:"blast_radius"`
	PriorityScore   int    `json:"priority_score"`
	PointsGain      int    `json:"points_gain"`
	EvidenceFile    string `json:"evidence_file,omitempty"`
	FixSnippet      string `json:"fix_snippet,omitempty"`
	AcceptanceCheck string `json:"acceptance_check,omitempty"`
	AgentPrompt     string `json:"agent_prompt,omitempty"`
}

type PlanPhase struct {
	Phase      int        `json:"phase"`
	Name       string     `json:"name"`
	PointsGain int        `json:"points_gain"`
	Tasks      []PlanTask `json:"tasks"`
}

type Plan struct {
	CurrentVerified   int         `json:"current_verified"`
	CurrentConfigured int         `json:"current_configured"`
	TargetScore       int         `json:"target_score"`
	Phases            []PlanPhase `json:"phases"`
}

type LayerScores struct {
	App     int `json:"app"`
	Infra   int `json:"infra"`
	Network int `json:"network"`
}

type Scores struct {
	Model           string         `json:"model"`
	Overall         int            `json:"overall"`          // Verified score
	VerifiedScore   int            `json:"verified_score"`   // Only resolved/verified items
	ConfiguredScore int            `json:"configured_score"` // Implemented + resolved items
	Layers          LayerScores    `json:"layers"`
	Nodes           map[string]int `json:"nodes"`
	Links           map[string]int `json:"links,omitempty"`
}

type VerificationReceipt struct {
	GapKey         string `json:"gap_key,omitempty"`
	Method         string `json:"method"` // prom-snapshot | prom-live | http-probe | tls-check | trace-check
	CheckedAt      string `json:"checked_at"`
	Target         string `json:"target"`
	Status         string `json:"status"` // pass | fail | unknown
	EvidenceOutput string `json:"evidence_output"`
}

// Strict WorkItem statuses: open -> in_progress -> implemented -> resolved -> regression.
const (
	StatusOpen        = "open"
	StatusInProgress  = "in_progress"
	StatusImplemented = "implemented"
	StatusResolved    = "resolved"
	StatusRegression  = "regression"
)

type WorkItem struct {
	GapKey                  string               `json:"gap_key"`
	Layer                   string               `json:"layer"`
	TargetID                string               `json:"target_id"`
	RuleID                  string               `json:"rule_id"`
	Severity                string               `json:"severity"`
	Phase                   int                  `json:"phase"`
	Title                   string               `json:"title"`
	Status                  string               `json:"status"`
	Owner                   string               `json:"owner,omitempty"`
	Milestone               string               `json:"milestone,omitempty"`
	ExternalRef             string               `json:"external_ref,omitempty"`
	BlastRadius             int                  `json:"blast_radius"`
	PointsGain              int                  `json:"points_gain"`
	EvidenceFile            string               `json:"evidence_file,omitempty"`
	FixSnippet              string               `json:"fix_snippet,omitempty"`
	AcceptanceCheck         string               `json:"acceptance_check,omitempty"`
	AgentPrompt             string               `json:"agent_prompt,omitempty"`
	VerificationReceiptJSON string               `json:"verification_receipt_json,omitempty"`
	VerificationReceipt     *VerificationReceipt `json:"verification_receipt,omitempty"`
	UpdatedAt               string               `json:"updated_at"`
}

type Snapshot struct {
	ID              int64  `json:"id"`
	RepoKey         string `json:"repo_key"`
	CreatedAt       string `json:"created_at"`
	VerifiedScore   int    `json:"verified_score"`
	ConfiguredScore int    `json:"configured_score"`
	AppScore        int    `json:"app_score"`
	InfraScore      int    `json:"infra_score"`
	NetworkScore    int    `json:"network_score"`
	OpenGaps        int    `json:"open_gaps"`
}

type NodeOverride struct {
	Label       string            `json:"label,omitempty"`
	Description string            `json:"description,omitempty"`
	Tier        *int              `json:"tier,omitempty"`
	Pinned      *bool             `json:"pinned,omitempty"`
	Pos         *Position         `json:"pos,omitempty"`
	RunsOn      []string          `json:"runs_on,omitempty"`
	Obs         map[string]bool   `json:"obs,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	UpdatedBy   string            `json:"updated_by,omitempty"`
	UpdatedAt   string            `json:"updated_at,omitempty"`
}

type EdgeOverride struct {
	TLS             string          `json:"tls,omitempty"`
	TracePropagated *bool           `json:"trace_propagated,omitempty"`
	NetworkVia      []string        `json:"network_via,omitempty"`
	Obs             map[string]bool `json:"obs,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	UpdatedBy       string          `json:"updated_by,omitempty"`
	UpdatedAt       string          `json:"updated_at,omitempty"`
}

type Dismissal struct {
	Reason    string `json:"reason"`
	UpdatedBy string `json:"updated_by,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type Overrides struct {
	Version       string                  `json:"version"`
	Journeys      []Journey               `json:"journeys"`
	Nodes         map[string]NodeOverride `json:"nodes"`
	Edges         map[string]EdgeOverride `json:"edges"`
	DismissedGaps map[string]Dismissal    `json:"dismissed_gaps"`
}

type Config struct {
	Project         string              `json:"project,omitempty"`
	Mode            string              `json:"mode,omitempty"`
	Allowlist       []string            `json:"allowlist,omitempty"`
	AgentCommand    string              `json:"agent_command,omitempty"`
	MaxConcurrency  int                 `json:"max_concurrency,omitempty"`
	TimeoutSeconds  int                 `json:"timeout_seconds,omitempty"`
	Detectors       map[string][]string `json:"detectors,omitempty"`
	PrometheusURL   string              `json:"prometheus_url,omitempty"`
}

type ProbeEvent struct {
	Type      string `json:"type"` // probe_start | probe_done | dispatch_log | dispatch_done | verify_done | snapshot
	Worker    string `json:"worker,omitempty"`
	TargetID  string `json:"target_id,omitempty"`
	GapKey    string `json:"gap_key,omitempty"`
	Message   string `json:"message"`
	Timestamp string `json:"timestamp"`
}
