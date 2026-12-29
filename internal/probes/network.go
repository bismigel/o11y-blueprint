package probes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"gopkg.in/yaml.v3"
)

type networkProbeResult struct {
	Nodes []*model.Node
	Edges []*model.Edge
}

type k8sNetDoc struct {
	Kind     string `yaml:"kind" json:"kind"`
	Metadata struct {
		Name      string            `yaml:"name" json:"name"`
		Namespace string            `yaml:"namespace" json:"namespace"`
		Labels    map[string]string `yaml:"labels" json:"labels"`
	} `yaml:"metadata" json:"metadata"`
	Spec struct {
		Selector    map[string]any `yaml:"selector" json:"selector"`
		PodSelector struct {
			MatchLabels map[string]string `yaml:"matchLabels" json:"matchLabels"`
		} `yaml:"podSelector" json:"podSelector"`
		TLS   []any `yaml:"tls" json:"tls"`
		Rules []struct {
			Host string `yaml:"host" json:"host"`
			HTTP struct {
				Paths []struct {
					Backend struct {
						Service struct {
							Name string `yaml:"name" json:"name"`
						} `yaml:"service" json:"service"`
					} `yaml:"backend" json:"backend"`
				} `yaml:"paths" json:"paths"`
			} `yaml:"http" json:"http"`
		} `yaml:"rules" json:"rules"`
	} `yaml:"spec" json:"spec"`
}

func probeNetwork(ctx context.Context, files []SourceFile, k8sDumpPath string) (networkProbeResult, error) {
	byID := map[string]*model.Node{}
	add := func(n *model.Node) {
		if ex, ok := byID[n.ID]; ok {
			for _, sf := range n.SourceFiles {
				ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
			}
			return
		}
		byID[n.ID] = n
	}

	for _, f := range files {
		select {
		case <-ctx.Done():
			return networkProbeResult{}, ctx.Err()
		default:
		}
		lower := strings.ToLower(f.Path)
		if !strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml") {
			continue
		}
		dec := yaml.NewDecoder(strings.NewReader(f.Content))
		for {
			var d k8sNetDoc
			if err := dec.Decode(&d); err != nil {
				break
			}
			if n := k8sNetDocToNode(d, f.Path, false); n != nil {
				add(n)
			}
		}
	}

	if k8sDumpPath != "" {
		b, err := os.ReadFile(k8sDumpPath)
		if err != nil {
			return networkProbeResult{}, err
		}
		var list struct {
			Items []k8sNetDoc `json:"items"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return networkProbeResult{}, err
		}
		vpath := "runtime/" + filepath.Base(k8sDumpPath)
		for _, it := range list.Items {
			if n := k8sNetDocToNode(it, vpath, true); n != nil {
				add(n)
			}
		}
	}

	nodes := make([]*model.Node, 0, len(byID))
	svcByName := map[string]*model.Node{}
	for _, n := range byID {
		nodes = append(nodes, n)
		if n.Kind == "service" {
			svcByName[n.Service] = n
		}
	}

	var edges []*model.Edge
	edgeSeen := map[string]bool{}
	for _, n := range nodes {
		if n.Kind == "ingress" && n.Identity != nil {
			for _, backend := range n.Identity.Backends {
				svc, ok := svcByName[Slug(backend)]
				if !ok {
					continue
				}
				eid := fmt.Sprintf("edge-%s-%s-http", Slug(n.ID), Slug(svc.ID))
				if edgeSeen[eid] {
					continue
				}
				edgeSeen[eid] = true
				tls := "unknown"
				if n.Obs.TLSExpiryAlert || (n.Obs.Evidence != nil && n.Obs.Evidence["tls"] != "") {
					tls = "yes"
				}
				ev := ""
				if len(n.SourceFiles) > 0 {
					ev = n.SourceFiles[0] + ":1"
				}
				edges = append(edges, &model.Edge{
					ID:       eid,
					Layer:    "network",
					From:     n.ID,
					To:       svc.ID,
					Protocol: "http",
					Relation: "routes_to",
					TLS:      tls,
					Evidence: map[string]string{"link": ev},
					Obs:      model.Observability{Evidence: map[string]string{}},
				})
			}
		}
	}

	return networkProbeResult{Nodes: nodes, Edges: edges}, nil
}

func k8sNetDocToNode(d k8sNetDoc, sourcePath string, runtimeDump bool) *model.Node {
	if d.Metadata.Name == "" {
		return nil
	}
	switch d.Kind {
	case "Service", "Ingress", "NetworkPolicy", "Gateway", "HTTPRoute":
	default:
		return nil
	}
	kind := strings.ToLower(d.Kind)
	name := d.Metadata.Name
	var hosts, backends []string
	for _, r := range d.Spec.Rules {
		if r.Host != "" {
			hosts = appendUnique(hosts, strings.ToLower(r.Host))
		}
		for _, p := range r.HTTP.Paths {
			if p.Backend.Service.Name != "" {
				backends = appendUnique(backends, Slug(p.Backend.Service.Name))
			}
		}
	}
	selectors := map[string]string{}
	for k, v := range d.Spec.Selector {
		if s, ok := v.(string); ok {
			selectors[k] = s
		}
	}
	if kind == "networkpolicy" {
		selectors = d.Spec.PodSelector.MatchLabels
	}
	obs := model.Observability{Evidence: map[string]string{}}
	if len(d.Spec.TLS) > 0 {
		obs.Evidence["tls"] = sourcePath + ":1"
	}
	return &model.Node{
		ID:                  fmt.Sprintf("net-%s-%s", kind, Slug(name)),
		Layer:               "network",
		Label:               fmt.Sprintf("%s %s", d.Kind, name),
		Description:         fmt.Sprintf("%s %s", d.Kind, name),
		Service:             Slug(name),
		Kind:                kind,
		Zone:                nsOrDefault(d.Metadata.Namespace),
		SourceFiles:         []string{sourcePath},
		DiscoveredInRuntime: runtimeDump,
		Identity: &model.Identity{
			Name:      Slug(name),
			Namespace: d.Metadata.Namespace,
			Labels:    d.Metadata.Labels,
			Hosts:     hosts,
			Selectors: selectors,
			Backends:  backends,
		},
		Obs: obs,
	}
}
