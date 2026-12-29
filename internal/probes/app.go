package probes

import (
	"context"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

type outboundCall struct {
	From            string
	Dest            string
	Protocol        string
	TLS             string
	TracePropagated bool
	Endpoint        *model.Endpoint
	Evidence        string
}

type appProbeResult struct {
	Nodes []*model.Node
	Calls []outboundCall
}

var (
	codeExt      = regexp.MustCompile(`(?i)\.(mjs|cjs|js|ts|tsx|jsx|py|go)$`)
	testFileRe   = regexp.MustCompile(`(?i)(_test\.go$|\.test\.|\.spec\.|(^|/)testdata/|(^|/)static/|smoke-browser)`)
	ignoreHostRe = regexp.MustCompile(`(?i)(example\.test$|example\.com$|w3\.org$|localhost$|127\.0\.0\.1$|^get$|^post$)`)

	urlCallRe    = regexp.MustCompile(`(?i)(?:fetch|axios\.\w+|http\.(?:Get|Post|NewRequest\w*)|requests\.(?:get|post)|httpx\.\w+)\s*\([^;\n]*?['"` + "`" + `](https?://([a-zA-Z0-9._-]+)(?::(\d+))?[^'"` + "`" + `]*)['"` + "`" + `]`)
	envServiceRe = regexp.MustCompile(`(?i)(?:http://|https://)([a-zA-Z0-9][a-zA-Z0-9_-]*)(?::(\d+))?`)
	dbConnRe     = regexp.MustCompile(`(?i)\b(?:pg\.Pool|pgxpool|postgres://|postgresql://|psycopg|sqlalchemy|DATABASE_URL)\b`)
	redisConnRe  = regexp.MustCompile(`(?i)\b(?:createClient|ioredis|redis\.Redis|redis://|REDIS_URL|go-redis)\b`)
	tracePropRe  = regexp.MustCompile(`(?i)\b(?:traceparent|otel\.GetTextMapPropagator|propagation\.Inject|opentelemetry\.propagate|W3CTraceContextPropagator)\b`)

	logsRe       = regexp.MustCompile(`(?i)\b(?:log/slog|slog\.NewJSONHandler|pino|winston|zerolog|zap\.New|structlog|logging\.getLogger)\b`)
	metricsRe    = regexp.MustCompile(`(?i)\b(?:prom-client|prometheus_client|client_golang/prometheus|promauto\.New|prometheus\.NewCounter|prometheus\.NewHistogram|otel\.Meter)\b`)
	rateRe       = regexp.MustCompile(`(?i)\b(?:NewCounter|NewCounterVec|Counter\(|_requests_total|_jobs_total)\b`)
	durationRe   = regexp.MustCompile(`(?i)\b(?:NewHistogram|NewHistogramVec|Histogram\(|_duration_seconds|_seconds)\b`)
	errorsRe     = regexp.MustCompile(`(?i)\b(?:failures_total|errors_total|status.*5\d\d|error_count)\b`)
	tracingRe    = regexp.MustCompile(`(?i)\b(?:@opentelemetry/|opentelemetry\.trace|go\.opentelemetry\.io/otel|telemetry\.Instrument|tracer\.Start|traceparent)\b`)
	cardRiskRe   = regexp.MustCompile(`(?i)\b(?:user_id|request_id|email|candidate_id)\b.*\b(?:labels|WithLabelValues)\b`)
	alertRuleRe  = regexp.MustCompile(`(?m)^\s*-?\s*alert:\s*([^\s#]+)`)
	sloRuleRe    = regexp.MustCompile(`(?m)^\s*-?\s*record:\s*slo:`)
	runbookRe    = regexp.MustCompile(`(?i)\brunbook_url\s*:`)
)

func probeApp(ctx context.Context, appFiles []SourceFile, allFiles []SourceFile, cfg *model.Config) appProbeResult {
	// Discover services by directory convention: services/<name>/, cmd/<name>/, or repo root.
	svcFiles := map[string][]SourceFile{}
	svcFramework := map[string]string{}

	for _, f := range appFiles {
		select {
		case <-ctx.Done():
			return appProbeResult{}
		default:
		}
		parts := strings.Split(f.Path, "/")
		var svc string
		if len(parts) >= 3 && (parts[0] == "services" || parts[0] == "cmd") {
			svc = Slug(parts[1])
		} else if len(parts) >= 2 && (parts[0] == "internal" || parts[0] == "pkg" || parts[0] == "src") {
			// Belongs to the primary app if cmd/<app> exists, else root.
			svc = "__shared__"
		} else {
			svc = "__root__"
		}
		svcFiles[svc] = append(svcFiles[svc], f)
	}

	// If services/* exists, drop __root__ unless it has code files.
	hasNamed := false
	for k := range svcFiles {
		if k != "__root__" && k != "__shared__" {
			hasNamed = true
			break
		}
	}
	if hasNamed {
		// Merge __shared__ into the primary Go service if one exists (e.g. cmd/easyshortlist -> app).
		if shared, ok := svcFiles["__shared__"]; ok {
			target := ""
			for k, files := range svcFiles {
				if k == "__root__" || k == "__shared__" {
					continue
				}
				for _, f := range files {
					if strings.HasPrefix(f.Path, "cmd/") && strings.HasSuffix(f.Path, "main.go") {
						target = k
						break
					}
				}
				if target != "" {
					break
				}
			}
			if target != "" {
				svcFiles[target] = append(svcFiles[target], shared...)
			}
			delete(svcFiles, "__shared__")
		}
		rootHasCode := false
		for _, f := range svcFiles["__root__"] {
			if codeExt.MatchString(f.Path) && !testFileRe.MatchString(f.Path) {
				rootHasCode = true
				break
			}
		}
		if !rootHasCode {
			delete(svcFiles, "__root__")
		}
	} else {
		// Single-service repo.
		all := append(svcFiles["__root__"], svcFiles["__shared__"]...)
		svcFiles = map[string][]SourceFile{"app": all}
	}

	// Gather alert/SLO files across repo + IaC.
	var alertFiles []SourceFile
	for _, f := range allFiles {
		if strings.HasSuffix(f.Path, ".yml") || strings.HasSuffix(f.Path, ".yaml") {
			if alertRuleRe.MatchString(f.Content) || sloRuleRe.MatchString(f.Content) {
				alertFiles = append(alertFiles, f)
			}
		}
	}

	var nodes []*model.Node
	var calls []outboundCall

	for svcID, files := range svcFiles {
		// Filter out CLI utility cmds that aren't servers/workers.
		if !isServiceDir(svcID, files) {
			continue
		}
		fw := detectFramework(files)
		svcFramework[svcID] = fw

		obs := model.Observability{Evidence: map[string]string{}}
		var srcList []string
		for _, f := range files {
			if !codeExt.MatchString(f.Path) {
				continue
			}
			srcList = append(srcList, f.Path)
			isTest := testFileRe.MatchString(f.Path)

			checkSig := func(flag *bool, key string, re *regexp.Regexp) {
				if *flag {
					return
				}
				if loc := re.FindStringIndex(f.Content); loc != nil {
					*flag = true
					obs.Evidence[key] = f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0]))
				}
			}
			checkSig(&obs.Logs, "logs", logsRe)
			checkSig(&obs.Metrics, "metrics", metricsRe)
			checkSig(&obs.Rate, "rate", rateRe)
			checkSig(&obs.Duration, "duration", durationRe)
			checkSig(&obs.Errors, "errors", errorsRe)
			checkSig(&obs.Tracing, "tracing", tracingRe)
			if !isTest {
				checkSig(&obs.CardinalityRisk, "cardinality_risk", cardRiskRe)
			}

			// Custom detectors from .o11y-blueprint.config.json
			if cfg != nil && cfg.Detectors != nil {
				for sig, patterns := range cfg.Detectors {
					for _, pat := range patterns {
						if re, err := regexp.Compile(pat); err == nil {
							if loc := re.FindStringIndex(f.Content); loc != nil {
								setObsField(&obs, sig, true)
								obs.Evidence[sig] = f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0]))
							}
						}
					}
				}
			}

			if isTest {
				continue
			}

			// Outbound HTTP calls (skipping test files & bogus hosts).
			hasTraceProp := tracePropRe.MatchString(f.Content)
			for _, m := range urlCallRe.FindAllStringSubmatchIndex(f.Content, -1) {
				rawURL := f.Content[m[2]:m[3]]
				u, err := url.Parse(rawURL)
				if err != nil || u.Hostname() == "" || ignoreHostRe.MatchString(u.Hostname()) {
					continue
				}
				port, _ := strconv.Atoi(u.Port())
				tls := "no"
				if u.Scheme == "https" {
					tls = "yes"
				}
				calls = append(calls, outboundCall{
					From:            svcID,
					Dest:            u.Hostname(),
					Protocol:        u.Scheme,
					TLS:             tls,
					TracePropagated: hasTraceProp,
					Endpoint:        &model.Endpoint{Scheme: u.Scheme, Host: u.Hostname(), Port: port},
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, m[0])),
				})
			}
			// Also detect internal service URLs in env/defaults (e.g. http://payments-api:3002).
			for _, m := range envServiceRe.FindAllStringSubmatchIndex(f.Content, -1) {
				host := f.Content[m[2]:m[3]]
				if ignoreHostRe.MatchString(host) || strings.Contains(host, ".") {
					continue
				}
				if Slug(host) == svcID {
					continue
				}
				port := 0
				if m[4] >= 0 && m[5] >= 0 {
					port, _ = strconv.Atoi(f.Content[m[4]:m[5]])
				}
				calls = append(calls, outboundCall{
					From:            svcID,
					Dest:            host,
					Protocol:        "http",
					TLS:             "no",
					TracePropagated: hasTraceProp,
					Endpoint:        &model.Endpoint{Scheme: "http", Host: host, Port: port},
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, m[0])),
				})
			}
			if loc := dbConnRe.FindStringIndex(f.Content); loc != nil {
				calls = append(calls, outboundCall{
					From:            svcID,
					Dest:            "pg-main",
					Protocol:        "postgres",
					TLS:             "unknown",
					TracePropagated: hasTraceProp,
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0])),
				})
			}
			if loc := redisConnRe.FindStringIndex(f.Content); loc != nil {
				calls = append(calls, outboundCall{
					From:            svcID,
					Dest:            "redis-queue",
					Protocol:        "redis",
					TLS:             "unknown",
					TracePropagated: hasTraceProp,
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0])),
				})
			}
		}

		// Bind alert/SLO rules mentioning this service.
		for _, af := range alertFiles {
			if !strings.Contains(strings.ToLower(af.Content), svcID) && !strings.Contains(strings.ToLower(af.Content), strings.ReplaceAll(svcID, "-", "_")) {
				continue
			}
			if !obs.ErrorRateAlert && strings.Contains(strings.ToLower(af.Content), "error") {
				obs.ErrorRateAlert = true
				obs.Evidence["error_rate"] = af.Path + ":1"
			}
			if !obs.LatencyAlert && (strings.Contains(strings.ToLower(af.Content), "latency") || strings.Contains(strings.ToLower(af.Content), "duration") || strings.Contains(strings.ToLower(af.Content), "time_to_score")) {
				obs.LatencyAlert = true
				obs.Evidence["latency"] = af.Path + ":1"
			}
			if !obs.SLODefined && sloRuleRe.MatchString(af.Content) {
				obs.SLODefined = true
				obs.Evidence["slo_defined"] = af.Path + ":1"
			}
			if !obs.RunbookURL && runbookRe.MatchString(af.Content) {
				obs.RunbookURL = true
				obs.Evidence["runbook_url"] = af.Path + ":1"
			}
		}

		zone := "Application services"
		if fw == "worker" || strings.Contains(svcID, "worker") {
			zone = "Background processing"
		}
		nodes = append(nodes, &model.Node{
			ID:          svcID,
			Layer:       "app",
			Label:       svcID,
			Description: fw + " service " + svcID,
			Service:     svcID,
			Kind:        fw,
			Zone:        zone,
			SourceFiles: srcList,
			Identity:    &model.Identity{Name: svcID, Labels: map[string]string{"app": svcID}},
			Obs:         obs,
		})
	}

	return appProbeResult{Nodes: nodes, Calls: calls}
}

func isServiceDir(svcID string, files []SourceFile) bool {
	if svcID == "app" {
		return true
	}
	for _, f := range files {
		base := filepath.Base(f.Path)
		if base == "package.json" || base == "requirements.txt" || base == "Dockerfile" {
			return true
		}
		if strings.HasSuffix(f.Path, ".go") && !testFileRe.MatchString(f.Path) {
			if strings.Contains(f.Content, "http.ListenAndServe") || strings.Contains(f.Content, "http.Server") || strings.Contains(f.Content, "mux.Handle") || strings.Contains(f.Content, "chi.NewRouter") {
				return true
			}
		}
		if strings.HasSuffix(f.Path, ".py") && !testFileRe.MatchString(f.Path) {
			if strings.Contains(f.Content, "HTTPServer") || strings.Contains(f.Content, "FastAPI") || strings.Contains(f.Content, "Flask") || strings.Contains(f.Content, "while True") {
				return true
			}
		}
	}
	return false
}

func detectFramework(files []SourceFile) string {
	for _, f := range files {
		switch {
		case strings.HasSuffix(f.Path, ".go"):
			return "go-http"
		case strings.HasSuffix(f.Path, ".py"):
			if strings.Contains(f.Content, "FastAPI") {
				return "fastapi"
			}
			if strings.Contains(f.Content, "HTTPServer") {
				return "python-http"
			}
			return "worker"
		case strings.HasSuffix(f.Path, ".js") || strings.HasSuffix(f.Path, ".ts"):
			if strings.Contains(f.Content, "express") {
				return "express"
			}
			return "node-http"
		}
	}
	return "service"
}
