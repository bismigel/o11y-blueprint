package probes

import (
	"context"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

var (
	codeExt      = regexp.MustCompile(`(?i)\.(mjs|cjs|js|ts|tsx|jsx|py|go|java|cs)$`)
	testFileRe   = regexp.MustCompile(`(?i)(_test\.go$|\.test\.|\.spec\.|(^|/)testdata/|(^|/)static/|(^|/)(?:docs|examples|fixtures|e2e)/|smoke-browser|fakeprovider)`)
	devCmdRe     = regexp.MustCompile(`(?i)^(devbox|eval|spread|contextbudget|evidenceprobe|lanescore|mock|seed|migrate)$`)
	ignoreHostRe = regexp.MustCompile(`(?i)(^localhost$|^127\.|^10\.|^192\.168\.|^0\.0\.0\.0$|example\.test$|example\.com$|w3\.org$|acme|^get$|^post$|^put$|^delete$|^http$|^https$|^node\d+$|ghcr\.io$|hub\.docker\.com$|github\.com$|iana\.org$|x-access-token)`)

	// Top-level directories that never denote an application service, even when they
	// contain a Dockerfile or language manifest.
	nonServiceDirs = map[string]bool{
		"docs": true, "doc": true, "examples": true, "example": true,
		"test": true, "tests": true, "e2e": true, "fixtures": true,
		"scripts": true, "deploy": true, "deployments": true, "charts": true,
		"helm": true, "kustomize": true, "kubernetes": true, "kubernetes-manifests": true,
		"manifests": true, "terraform": true, "infra": true, "infra-repo": true,
		"istio-manifests": true, "release": true, "protos": true, "web": true,
		"static": true, "assets": true, ".github": true, "cmd": true,
		"services": true, "src": true, "internal": true, "pkg": true, "server": true,
	}

	routeRe      = regexp.MustCompile(`(?i)(?:app|router|mux|r)\.(get|post|put|delete|patch|handlefunc)\s*\(\s*['"` + "`" + `]((?:(?:GET|POST|PUT|DELETE|PATCH)\s+)?/[^'"` + "`" + `]*)['"` + "`" + `]`)
	urlCallRe    = regexp.MustCompile(`(?i)(?:fetch|axios\.\w+|http\.(?:Get|Post|NewRequest\w*)|requests\.(?:get|post)|httpx\.\w+)\s*\([^;\n]*?['"` + "`" + `](https?://([a-zA-Z0-9._-]+)(?::(\d+))?[^'"` + "`" + `]*)['"` + "`" + `]`)
	envServiceRe = regexp.MustCompile(`(?i)(?:http://|https://)([a-zA-Z0-9][a-zA-Z0-9.-]*)(?::(\d+))?`)
	dbConnRe     = regexp.MustCompile(`(?i)\b(?:pg\.Pool|pgxpool|postgres://|postgresql://|psycopg|sqlalchemy|DATABASE_URL)\b`)
	redisConnRe  = regexp.MustCompile(`(?i)\b(?:createClient|ioredis|redis\.Redis|redis://|REDIS_URL|REDIS_ADDR|go-redis|StackExchange\.Redis)\b`)
	tracePropRe  = regexp.MustCompile(`(?i)\b(?:traceparent|otel\.GetTextMapPropagator|propagation\.Inject|opentelemetry\.propagate|W3CTraceContextPropagator|otelgrpc|OpenTelemetry\.Context\.Propagation)\b`)

	logsRe    = regexp.MustCompile(`(?i)\b(?:log/slog|slog\.NewJSONHandler|pino|winston|bunyan|zerolog|zap\.New|logrus|structlog|logging\.getLogger|LogManager\.getLogger|org\.apache\.logging\.log4j|org\.slf4j|ILogger|Microsoft\.Extensions\.Logging)\b`)
	metricsRe = regexp.MustCompile(`(?i)(?:\b(?:prom-client|prometheus_client|client_golang/prometheus|promauto\.New|prometheus\.NewCounter|prometheus\.NewHistogram|otel\.Meter|AddMeter|MeterProvider|io\.opentelemetry\.api\.metrics|http_requests_total|http_request_duration_seconds|request_duration_seconds)\b|#\s*TYPE\s+\w+\s+(?:counter|histogram|gauge|summary))`)
	tracingRe = regexp.MustCompile(`(?i)\b(?:@opentelemetry/|opentelemetry\.trace|opentelemetry\.sdk|opentelemetry\.instrumentation|go\.opentelemetry\.io/otel|io\.opentelemetry|OpenTelemetry\.Trace|AddOpenTelemetry|otelgrpc|telemetry\.Instrument|tracer\.Start|traceparent)\b`)
)

func probeApp(ctx context.Context, project string, files []SourceFile) ([]model.Node, []AppCall, []AppEntrypoint) {
	// Pure IaC / GitOps / documentation repos with zero application code files
	// produce no app nodes at all (no phantom "app" node).
	hasCode := false
	for _, f := range files {
		if codeExt.MatchString(f.Path) && !testFileRe.MatchString(f.Path) {
			hasCode = true
			break
		}
	}
	if !hasCode {
		return nil, nil, nil
	}

	// Detect polyglot microservice layout under src/<service>/ (e.g. Online Boutique, OTel Demo)
	// by checking whether src/<dir>/ contains its own Dockerfile or language manifest.
	srcServiceDirs := map[string]bool{}
	for _, f := range files {
		parts := strings.Split(f.Path, "/")
		if len(parts) >= 3 && parts[0] == "src" {
			base := filepath.Base(f.Path)
			if base == "Dockerfile" || base == "go.mod" || base == "package.json" || base == "requirements.txt" || base == "pom.xml" || base == "build.gradle" || strings.HasSuffix(base, ".csproj") {
				srcServiceDirs[parts[1]] = true
			}
		}
	}

	// Detect top-level microservice directories (e.g. vote/, result/, worker/, backend/)
	// that contain their own service manifest, excluding non-service directories.
	topServiceDirs := map[string]bool{}
	for _, f := range files {
		parts := strings.Split(f.Path, "/")
		if len(parts) >= 2 && !nonServiceDirs[parts[0]] {
			base := filepath.Base(f.Path)
			if base == "Dockerfile" || base == "go.mod" || base == "package.json" || base == "requirements.txt" || base == "pyproject.toml" || base == "pom.xml" || base == "build.gradle" || strings.HasSuffix(base, ".csproj") {
				topServiceDirs[parts[0]] = true
			}
		}
	}

	svcFiles := map[string][]SourceFile{}
	for _, f := range files {
		select {
		case <-ctx.Done():
			return nil, nil, nil
		default:
		}
		parts := strings.Split(f.Path, "/")
		svc := "__root__"
		if len(parts) >= 3 && (parts[0] == "services" || parts[0] == "cmd") {
			name := Slug(parts[1])
			if parts[0] == "cmd" && devCmdRe.MatchString(name) {
				continue
			}
			svc = name
		} else if len(parts) >= 3 && parts[0] == "src" && srcServiceDirs[parts[1]] {
			svc = Slug(parts[1])
		} else if len(parts) >= 2 && topServiceDirs[parts[0]] {
			svc = Slug(parts[0])
		} else if len(parts) >= 2 && (parts[0] == "internal" || parts[0] == "pkg" || parts[0] == "src" || parts[0] == "server") {
			svc = "__shared__"
		}
		svcFiles[svc] = append(svcFiles[svc], f)
	}

	// Deterministically select the primary app service for __shared__ (internal/, pkg/, src/).
	var namedKeys []string
	for k := range svcFiles {
		if k != "__root__" && k != "__shared__" {
			namedKeys = append(namedKeys, k)
		}
	}
	sort.Strings(namedKeys)

	if len(namedKeys) > 0 {
		if shared, ok := svcFiles["__shared__"]; ok {
			target := ""
			projSlug := Slug(project)
			// 1. Prefer service matching the project/repo name (e.g. cmd/easyshortlist).
			for _, k := range namedKeys {
				if k == projSlug {
					target = k
					break
				}
			}
			// 2. Next prefer a cmd/<name> Go entrypoint.
			if target == "" {
				for _, k := range namedKeys {
					for _, f := range svcFiles[k] {
						if strings.HasPrefix(f.Path, "cmd/") && strings.HasSuffix(f.Path, ".go") {
							target = k
							break
						}
					}
					if target != "" {
						break
					}
				}
			}
			// 3. Fallback to first sorted service.
			if target == "" {
				target = namedKeys[0]
			}
			svcFiles[target] = append(svcFiles[target], shared...)
			delete(svcFiles, "__shared__")
		}
		delete(svcFiles, "__root__")
	} else {
		all := append(svcFiles["__root__"], svcFiles["__shared__"]...)
		svcFiles = map[string][]SourceFile{"app": all}
		namedKeys = []string{"app"}
	}

	// Collect known sibling service names so adapter/env references link cleanly.
	knownServices := map[string]bool{}
	for _, k := range namedKeys {
		if isService(k, svcFiles[k]) {
			knownServices[k] = true
		}
	}

	var nodes []model.Node
	var calls []AppCall
	var entrypoints []AppEntrypoint

	for _, svcID := range namedKeys {
		list := svcFiles[svcID]
		if !isService(svcID, list) {
			continue
		}
		fw := detectFramework(list)
		obs := model.Observability{Evidence: map[string]string{}}
		var srcFiles []string

		for _, f := range list {
			if !codeExt.MatchString(f.Path) {
				continue
			}
			srcFiles = append(srcFiles, f.Path)
			isTest := testFileRe.MatchString(f.Path)

			if !obs.REDMetrics {
				if loc := metricsRe.FindStringIndex(f.Content); loc != nil {
					obs.REDMetrics = true
					obs.Evidence["red_metrics"] = f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0]))
				}
			}
			if !obs.TraceEnabled {
				if loc := tracingRe.FindStringIndex(f.Content); loc != nil {
					obs.TraceEnabled = true
					obs.Evidence["trace_enabled"] = f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0]))
				}
			}
			if !obs.LogCorrelation {
				if loc := logsRe.FindStringIndex(f.Content); loc != nil {
					obs.LogCorrelation = true
					obs.Evidence["log_correlation"] = f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0]))
				}
			}

			if isTest {
				continue
			}

			// Discover HTTP routes / entrypoints (filtering out healthz/readyz/metrics).
			for _, m := range routeRe.FindAllStringSubmatchIndex(f.Content, -1) {
				method := strings.ToUpper(f.Content[m[2]:m[3]])
				rawPath := strings.TrimSpace(f.Content[m[4]:m[5]])
				cleanPath := rawPath
				if fields := strings.Fields(rawPath); len(fields) == 2 {
					method = strings.ToUpper(fields[0])
					cleanPath = fields[1]
				}
				if method == "HANDLEFUNC" {
					method = "HTTP"
				}
				if cleanPath == "/" || cleanPath == "/health" || cleanPath == "/healthz" || cleanPath == "/readyz" || cleanPath == "/metrics" {
					continue
				}
				entrypoints = append(entrypoints, AppEntrypoint{
					Service:  svcID,
					Route:    method + " " + cleanPath,
					Evidence: f.Path + ":" + strconv.Itoa(LineOf(f.Content, m[0])),
				})
			}

			hasTraceProp := tracePropRe.MatchString(f.Content)
			for _, m := range urlCallRe.FindAllStringSubmatchIndex(f.Content, -1) {
				rawURL := f.Content[m[2]:m[3]]
				u, err := url.Parse(rawURL)
				if err != nil || u.Hostname() == "" || ignoreHostRe.MatchString(u.Hostname()) {
					continue
				}
				tls := "no"
				if u.Scheme == "https" {
					tls = "yes"
				}
				calls = append(calls, AppCall{
					From: svcID, Dest: u.Hostname(), Protocol: u.Scheme, TLS: tls,
					TracePropagated: hasTraceProp, TargetURL: rawURL,
					Evidence: f.Path + ":" + strconv.Itoa(LineOf(f.Content, m[0])),
				})
			}
			for _, m := range envServiceRe.FindAllStringSubmatchIndex(f.Content, -1) {
				host := strings.ToLower(f.Content[m[2]:m[3]])
				if ignoreHostRe.MatchString(host) || Slug(host) == svcID {
					continue
				}
				// Only treat single-label internal service names (e.g. payments-api, extractor, redactor)
				// or explicit known internal hosts from env URLs — skip arbitrary doc URLs.
				if strings.Contains(host, ".") && !strings.HasSuffix(host, ".internal") && !strings.HasSuffix(host, ".svc") {
					continue
				}
				calls = append(calls, AppCall{
					From: svcID, Dest: host, Protocol: "http", TLS: "no",
					TracePropagated: hasTraceProp,
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, m[0])),
				})
			}
			// Detect sibling service adapters (e.g. internal/adapters/extractor, internal/adapters/redactor, internal/adapters/kratos).
			for sib := range knownServices {
				if sib == svcID {
					continue
				}
				if strings.Contains(f.Path, "adapters/"+sib+"/") || strings.Contains(f.Content, strings.ToUpper(sib)+"_URL") {
					calls = append(calls, AppCall{
						From: svcID, Dest: sib, Protocol: "http", TLS: "no",
						TracePropagated: hasTraceProp,
						Evidence:        f.Path + ":1",
					})
				}
			}
			if loc := dbConnRe.FindStringIndex(f.Content); loc != nil {
				calls = append(calls, AppCall{
					From: svcID, Dest: "postgres", Protocol: "postgres", TLS: "unknown",
					TracePropagated: hasTraceProp,
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0])),
				})
			}
			if loc := redisConnRe.FindStringIndex(f.Content); loc != nil {
				calls = append(calls, AppCall{
					From: svcID, Dest: "redis-queue", Protocol: "redis", TLS: "unknown",
					TracePropagated: hasTraceProp,
					Evidence:        f.Path + ":" + strconv.Itoa(LineOf(f.Content, loc[0])),
				})
			}
		}

		nodes = append(nodes, model.Node{
			ID:          svcID,
			Layer:       "app",
			Label:       svcID,
			Service:     svcID,
			Kind:        fw,
			SourceFiles: srcFiles,
			Identity:    &model.Identity{Name: svcID, Labels: map[string]string{"app": svcID}},
			Obs:         obs,
		})
	}
	return nodes, calls, entrypoints
}

func isService(svcID string, files []SourceFile) bool {
	if svcID == "app" {
		return true
	}
	hasCmdGo := false
	hasServerFile := false
	for _, f := range files {
		base := filepath.Base(f.Path)
		if base == "package.json" || base == "requirements.txt" || base == "pyproject.toml" || base == "Dockerfile" || base == "go.mod" || base == "pom.xml" || base == "build.gradle" || strings.HasSuffix(base, ".csproj") {
			return true
		}
		serverFile := strings.Contains(f.Content, "http.ListenAndServe") || strings.Contains(f.Content, "http.Server") || strings.Contains(f.Content, "mux.Handle") || strings.Contains(f.Content, "chi.NewRouter") || strings.Contains(f.Content, "grpc.NewServer")
		if serverFile {
			hasServerFile = true
		}
		if strings.HasSuffix(f.Path, ".go") && !testFileRe.MatchString(f.Path) {
			if serverFile {
				return true
			}
			if strings.HasPrefix(f.Path, "cmd/") {
				hasCmdGo = true
			}
		}
	}
	// A cmd/<name> Go entrypoint counts as a service when the repo has any
	// HTTP/gRPC server file (e.g. cmd/memos delegating to server/).
	return hasCmdGo && hasServerFile
}

func detectFramework(files []SourceFile) string {
	for _, f := range files {
		switch {
		case strings.HasSuffix(f.Path, ".go"):
			if strings.Contains(f.Content, "grpc.NewServer") && !strings.Contains(f.Content, "http.ListenAndServe") {
				return "go-grpc"
			}
			return "go-http"
		case strings.HasSuffix(f.Path, ".java"):
			if strings.Contains(f.Content, "io.grpc") {
				return "java-grpc"
			}
			return "java"
		case strings.HasSuffix(f.Path, ".cs"):
			if strings.Contains(f.Content, "MapGrpcService") || strings.Contains(f.Content, "Grpc") {
				return "dotnet-grpc"
			}
			return "dotnet"
		case strings.HasSuffix(f.Path, ".py"):
			if strings.Contains(f.Content, "grpc.server") {
				return "python-grpc"
			}
			if strings.Contains(f.Content, "HTTPServer") || strings.Contains(f.Content, "FastAPI") || strings.Contains(f.Content, "Flask") {
				return "python-http"
			}
			return "python-worker"
		case strings.HasSuffix(f.Path, ".js") || strings.HasSuffix(f.Path, ".ts"):
			if strings.Contains(f.Content, "@grpc/grpc-js") || strings.Contains(f.Content, "grpc.Server") {
				return "node-grpc"
			}
			if strings.Contains(f.Content, "express") {
				return "express"
			}
			return "node-http"
		}
	}
	return "service"
}
