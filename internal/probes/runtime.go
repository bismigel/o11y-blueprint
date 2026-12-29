package probes

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
)

type PromTarget struct {
	Labels  map[string]string
	Health  string
	Dropped bool
}

type runtimeProbeResult struct {
	Targets     []PromTarget
	VirtualPath string
	TargetFiles []string
}

func probeRuntime(ctx context.Context, promPaths []string) (runtimeProbeResult, error) {
	var all []PromTarget
	var files []string
	var lastVirt string

	for _, p := range promPaths {
		select {
		case <-ctx.Done():
			return runtimeProbeResult{}, ctx.Err()
		default:
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return runtimeProbeResult{}, fmt.Errorf("read prom-targets %s: %w", filepath.Base(p), err)
		}
		vpath := "prometheus/" + filepath.Base(p)
		lastVirt = vpath
		files = append(files, vpath)

		rawTargets, err := extractPromArray(b)
		if err != nil {
			return runtimeProbeResult{}, fmt.Errorf("parse prom-targets %s: %w", filepath.Base(p), err)
		}
		for _, rt := range rawTargets {
			labels := map[string]string{}
			for k, v := range rt.DiscoveredLabels {
				labels[k] = v
			}
			for k, v := range rt.Labels {
				labels[k] = v
			}
			health := rt.Health
			if health == "" {
				health = rt.Status
			}
			dropped := rt.Dropped || rt.DroppedReason != ""
			all = append(all, PromTarget{Labels: labels, Health: strings.ToLower(health), Dropped: dropped})
		}
	}
	return runtimeProbeResult{Targets: all, VirtualPath: lastVirt, TargetFiles: files}, nil
}

type rawPromTarget struct {
	Labels           map[string]string `json:"labels"`
	DiscoveredLabels map[string]string `json:"discoveredLabels"`
	Health           string            `json:"health"`
	Status           string            `json:"status"`
	Dropped          bool              `json:"dropped"`
	DroppedReason    string            `json:"droppedReason"`
}

func extractPromArray(b []byte) ([]rawPromTarget, error) {
	var direct []rawPromTarget
	if err := json.Unmarshal(b, &direct); err == nil {
		return direct, nil
	}
	var wrapped struct {
		Data    json.RawMessage `json:"data"`
		Targets []rawPromTarget `json:"targets"`
	}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return nil, err
	}
	if len(wrapped.Targets) > 0 {
		return wrapped.Targets, nil
	}
	var dataArr []rawPromTarget
	if err := json.Unmarshal(wrapped.Data, &dataArr); err == nil {
		return dataArr, nil
	}
	var active struct {
		ActiveTargets []rawPromTarget `json:"activeTargets"`
	}
	if err := json.Unmarshal(wrapped.Data, &active); err == nil {
		return active.ActiveTargets, nil
	}
	return nil, fmt.Errorf("expected array or {data:{activeTargets:[...]}}")
}

func applyPromTargets(nodes []*model.Node, targets []PromTarget, virtualPath string) map[string]model.VerificationReceipt {
	receipts := map[string]model.VerificationReceipt{}
	if len(targets) == 0 {
		return receipts
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, n := range nodes {
		if n.Runtime == nil && n.Kind != "service" {
			continue
		}
		var matched []PromTarget
		for _, t := range targets {
			if !t.Dropped && matchesPromTarget(n, t) {
				matched = append(matched, t)
			}
		}
		up := false
		for _, t := range matched {
			if t.Health == "up" {
				up = true
				break
			}
		}
		if up {
			n.Obs.ScrapeTarget = true
			n.ScrapeStatus = "up"
			if n.Obs.Evidence == nil {
				n.Obs.Evidence = map[string]string{}
			}
			n.Obs.Evidence["scrape_target"] = virtualPath + ":1"
			gapKey := fmt.Sprintf("%s:%s:scrape_target", n.Layer, n.ID)
			receipts[gapKey] = model.VerificationReceipt{
				GapKey:         gapKey,
				Method:         "prom-snapshot",
				CheckedAt:      now,
				Target:         n.ID,
				Status:         "pass",
				EvidenceOutput: fmt.Sprintf("Prometheus snapshot %s reports health=up for %s", virtualPath, n.Service),
			}
		} else if len(matched) > 0 {
			n.Obs.ScrapeTarget = false
			n.ScrapeStatus = "down"
			gapKey := fmt.Sprintf("%s:%s:scrape_target", n.Layer, n.ID)
			receipts[gapKey] = model.VerificationReceipt{
				GapKey:         gapKey,
				Method:         "prom-snapshot",
				CheckedAt:      now,
				Target:         n.ID,
				Status:         "fail",
				EvidenceOutput: fmt.Sprintf("Prometheus snapshot %s reports health=down for %s", virtualPath, n.Service),
			}
		} else {
			n.Obs.ScrapeTarget = false
			n.ScrapeStatus = "missing"
		}
	}
	return receipts
}

func matchesPromTarget(n *model.Node, t PromTarget) bool {
	L := t.Labels
	ns := L["namespace"]
	if ns == "" {
		ns = L["__meta_kubernetes_namespace"]
	}
	if ns != "" && n.Identity != nil && n.Identity.Namespace != "" && ns != n.Identity.Namespace {
		return false
	}
	name := n.Service
	if n.Identity != nil && n.Identity.Name != "" {
		name = n.Identity.Name
	}
	if n.Runtime != nil && n.Runtime.Type == "host" {
		inst := strings.SplitN(L["instance"], ":", 2)[0]
		if L["node"] == name || L["nodename"] == name || L["host"] == name || inst == name {
			return true
		}
	}
	if L["service"] == name || L["__meta_kubernetes_service_name"] == name {
		return true
	}
	if L["__meta_kubernetes_pod_owner_name"] == name || L["owner"] == name {
		return true
	}
	return false
}

// VerifyLive performs a strictly read-only live verification check gated by Policy.
func VerifyLive(ctx context.Context, pol *policy.Policy, gapKey, target, method string) (model.VerificationReceipt, error) {
	if err := pol.CheckLiveVerify(target); err != nil {
		return model.VerificationReceipt{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	now := time.Now().UTC().Format(time.RFC3339)

	switch method {
	case "tls-check":
		host := strings.TrimPrefix(strings.TrimPrefix(target, "https://"), "http://")
		if idx := strings.IndexByte(host, '/'); idx > 0 {
			host = host[:idx]
		}
		if !strings.Contains(host, ":") {
			host += ":443"
		}
		dialer := &net.Dialer{Timeout: 8 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", host, &tls.Config{MinVersion: tls.VersionTLS12})
		if err != nil {
			return model.VerificationReceipt{
				GapKey: gapKey, Method: "tls-check", CheckedAt: now, Target: target,
				Status: "fail", EvidenceOutput: err.Error(),
			}, nil
		}
		defer conn.Close()
		certs := conn.ConnectionState().PeerCertificates
		if len(certs) == 0 {
			return model.VerificationReceipt{
				GapKey: gapKey, Method: "tls-check", CheckedAt: now, Target: target,
				Status: "fail", EvidenceOutput: "no peer certificates",
			}, nil
		}
		exp := certs[0].NotAfter
		days := int(time.Until(exp).Hours() / 24)
		status := "pass"
		if days < 14 {
			status = "fail"
		}
		return model.VerificationReceipt{
			GapKey: gapKey, Method: "tls-check", CheckedAt: now, Target: target,
			Status:         status,
			EvidenceOutput: fmt.Sprintf("TLS cert subject=%s expires=%s (%d days remaining)", certs[0].Subject.CommonName, exp.Format(time.RFC3339), days),
		}, nil

	default:
		// Strictly read-only HEAD/GET with no redirects.
		req, err := http.NewRequestWithContext(tctx, http.MethodGet, target, nil)
		if err != nil {
			return model.VerificationReceipt{}, err
		}
		client := &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		start := time.Now()
		resp, err := client.Do(req)
		dur := time.Since(start)
		if err != nil {
			return model.VerificationReceipt{
				GapKey: gapKey, Method: "http-probe", CheckedAt: now, Target: target,
				Status: "fail", EvidenceOutput: err.Error(),
			}, nil
		}
		_ = resp.Body.Close()
		status := "pass"
		if resp.StatusCode >= 400 {
			status = "fail"
		}
		return model.VerificationReceipt{
			GapKey: gapKey, Method: "http-probe", CheckedAt: now, Target: target,
			Status:         status,
			EvidenceOutput: fmt.Sprintf("HTTP %d in %dms (read-only, no redirects)", resp.StatusCode, dur.Milliseconds()),
		}, nil
	}
}
