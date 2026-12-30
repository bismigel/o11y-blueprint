package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SyncOptions configures a strictly read-only runtime snapshot capture from
// Kubernetes (via local kubectl) and/or Prometheus/VictoriaMetrics.
type SyncOptions struct {
	OutDir        string
	Namespace     string
	K8sContext    string
	PromURL       string // http(s)://... OR k8s://<namespace>/<service>:<port>
	LogsURL       string // http(s)://... OR k8s://<namespace>/<service>:<port> (VictoriaLogs)
	TracesURL     string // http(s)://... OR k8s://<namespace>/<service>:<port> (VictoriaTraces / Jaeger)
	KubectlBinary string
	ExecRunner    func(ctx context.Context, bin string, args ...string) ([]byte, error)
}

// SyncResult reports which fresh read-only runtime snapshots were captured.
type SyncResult struct {
	K8sDumpPath     string `json:"k8s_dump_path,omitempty"`
	K8sItemCount    int    `json:"k8s_item_count"`
	PromTargetsPath string `json:"prom_targets_path,omitempty"`
	PromTargetCount int    `json:"prom_target_count"`
	Namespace       string `json:"namespace,omitempty"`
	PromURL         string `json:"prom_url,omitempty"`
	LogsURL         string `json:"logs_url,omitempty"`
	TracesURL       string `json:"traces_url,omitempty"`
	Notes           string `json:"notes,omitempty"`
}

func defaultExec(ctx context.Context, bin string, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%s %s: %w (%s)", bin, strings.Join(args, " "), err, msg)
	}
	return out, nil
}

// parseK8sProxyURL parses "k8s://<namespace>/<service>:<port>" into its raw
// Kubernetes API service proxy base path.
func parseK8sProxyURL(raw string) (ns, svc, port string, ok bool) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "k8s://") {
		return "", "", "", false
	}
	rest := strings.TrimPrefix(strings.TrimSpace(raw), "k8s://")
	rest = strings.TrimPrefix(rest, "K8S://")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	ns = parts[0]
	svcPort := strings.SplitN(parts[1], ":", 2)
	svc = svcPort[0]
	if len(svcPort) == 2 && svcPort[1] != "" {
		port = svcPort[1]
	}
	return ns, svc, port, svc != ""
}

func k8sProxyRawPath(ns, svc, port, apiPath string) string {
	target := "http:" + svc
	if port != "" {
		target += ":" + port
	}
	return fmt.Sprintf("/api/v1/namespaces/%s/services/%s/proxy%s", ns, target, apiPath)
}

// SyncRuntime runs strictly read-only `kubectl get` and Prometheus/VictoriaMetrics
// `/api/v1/targets` queries, writing fresh JSON snapshots into opts.OutDir.
func SyncRuntime(ctx context.Context, opts SyncOptions) (*SyncResult, error) {
	if opts.OutDir == "" {
		return nil, fmt.Errorf("out_dir is required")
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	bin := opts.KubectlBinary
	if bin == "" {
		bin = "kubectl"
	}
	run := opts.ExecRunner
	if run == nil {
		run = defaultExec
	}

	res := &SyncResult{
		Namespace: strings.TrimSpace(opts.Namespace),
		PromURL:   strings.TrimSpace(opts.PromURL),
		LogsURL:   strings.TrimSpace(opts.LogsURL),
		TracesURL: strings.TrimSpace(opts.TracesURL),
	}
	var notes []string

	// 1. Read-only Kubernetes snapshot (nodes + namespace workloads/pods/services/ingresses).
	if res.Namespace != "" {
		baseArgs := []string{}
		if opts.K8sContext != "" {
			baseArgs = append(baseArgs, "--context", opts.K8sContext)
		}
		var mergedItems []json.RawMessage
		fetchList := func(extra ...string) error {
			args := append(append([]string{}, baseArgs...), extra...)
			raw, err := run(ctx, bin, args...)
			if err != nil {
				return err
			}
			var lst struct {
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(raw, &lst); err != nil {
				return fmt.Errorf("parse kubectl json: %w", err)
			}
			mergedItems = append(mergedItems, lst.Items...)
			return nil
		}

		if err := fetchList("get", "nodes", "-o", "json"); err != nil {
			notes = append(notes, "kubectl nodes skipped: "+err.Error())
		}
		if err := fetchList("get", "deployments,statefulsets,daemonsets,replicasets,pods,services,ingresses", "-n", res.Namespace, "-o", "json"); err != nil {
			return nil, fmt.Errorf("kubectl namespace %q: %w", res.Namespace, err)
		}
		payload, err := json.MarshalIndent(map[string]any{
			"apiVersion": "v1",
			"kind":       "List",
			"items":      mergedItems,
		}, "", "  ")
		if err != nil {
			return nil, err
		}
		dumpPath := filepath.Join(opts.OutDir, "k8s-live-dump.json")
		if err := os.WriteFile(dumpPath, payload, 0o644); err != nil {
			return nil, err
		}
		res.K8sDumpPath = dumpPath
		res.K8sItemCount = len(mergedItems)
		notes = append(notes, fmt.Sprintf("Captured %d K8s objects from namespace %q", len(mergedItems), res.Namespace))
	}

	// 2. Read-only Prometheus / VictoriaMetrics active targets snapshot.
	if res.PromURL != "" {
		var raw []byte
		var err error
		if ns, svc, port, ok := parseK8sProxyURL(res.PromURL); ok {
			args := []string{}
			if opts.K8sContext != "" {
				args = append(args, "--context", opts.K8sContext)
			}
			args = append(args, "get", "--raw", k8sProxyRawPath(ns, svc, port, "/api/v1/targets"))
			raw, err = run(ctx, bin, args...)
		} else {
			tctx, cancel := context.WithTimeout(ctx, 12*time.Second)
			defer cancel()
			u := strings.TrimRight(res.PromURL, "/") + "/api/v1/targets"
			req, rerr := http.NewRequestWithContext(tctx, http.MethodGet, u, nil)
			if rerr != nil {
				err = rerr
			} else {
				resp, herr := (&http.Client{Timeout: 12 * time.Second}).Do(req)
				if herr != nil {
					err = herr
				} else {
					raw, err = io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
					_ = resp.Body.Close()
					if err == nil && resp.StatusCode >= 400 {
						err = fmt.Errorf("HTTP %d from %s", resp.StatusCode, u)
					}
				}
			}
		}
		if err != nil {
			notes = append(notes, "Prom targets skipped: "+err.Error())
		} else {
			promPath := filepath.Join(opts.OutDir, "prom-live-targets.json")
			if werr := os.WriteFile(promPath, raw, 0o644); werr != nil {
				return nil, werr
			}
			targets, _ := loadPromTargets([]string{promPath})
			res.PromTargetsPath = promPath
			res.PromTargetCount = len(targets)
			notes = append(notes, fmt.Sprintf("Captured %d Prometheus/VictoriaMetrics scrape targets", len(targets)))
		}
	}

	res.Notes = strings.Join(notes, "; ")
	return res, nil
}

// queryK8sOrHTTP fetches a read-only GET endpoint via either kubectl's service
// proxy (for k8s://<ns>/<svc>:<port>) or a direct HTTP GET request.
func queryK8sOrHTTP(ctx context.Context, baseURL, apiPath string) ([]byte, int, error) {
	if ns, svc, port, ok := parseK8sProxyURL(baseURL); ok {
		b, err := defaultExec(ctx, "kubectl", "get", "--raw", k8sProxyRawPath(ns, svc, port, apiPath))
		if err != nil {
			return nil, 0, err
		}
		return b, 200, nil
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u := strings.TrimRight(baseURL, "/") + apiPath
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	return b, resp.StatusCode, err
}

// queryPromK8sProxy executes a read-only PromQL instant query through kubectl's
// service proxy when PromURL uses the k8s://<ns>/<svc>:<port> scheme.
func queryPromK8sProxy(ctx context.Context, promURL, query string) ([]byte, error) {
	ns, svc, port, ok := parseK8sProxyURL(promURL)
	if !ok {
		return nil, fmt.Errorf("not a k8s:// proxy URL")
	}
	rawPath := k8sProxyRawPath(ns, svc, port, "/api/v1/query?query="+url.QueryEscape(query))
	return defaultExec(ctx, "kubectl", "get", "--raw", rawPath)
}
