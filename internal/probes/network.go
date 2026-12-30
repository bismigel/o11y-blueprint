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
		Ports []struct {
			Port int `yaml:"port" json:"port"`
		} `yaml:"ports" json:"ports"`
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

func probeNetwork(ctx context.Context, project string, files []SourceFile, k8sDumpPath string) ([]model.Node, []model.Edge, error) {
	byID := map[string]*model.Node{}
	add := func(n model.Node) {
		if ex, ok := byID[n.ID]; ok {
			for _, sf := range n.SourceFiles {
				ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
			}
			return
		}
		cp := n
		byID[n.ID] = &cp
	}

	for _, f := range files {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		default:
		}
		lower := strings.ToLower(f.Path)
		if !strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml") {
			continue
		}
		isExternal := strings.HasPrefix(f.Path, "iac/")
		dec := yaml.NewDecoder(strings.NewReader(f.Content))
		for {
			var d k8sNetDoc
			if err := dec.Decode(&d); err != nil {
				break
			}
			if n, ok := k8sNetToNode(d, f.Path, false); ok {
				if isExternal && !inExternalScope(project, n) {
					continue
				}
				add(n)
			}
		}
	}

	if k8sDumpPath != "" {
		b, err := os.ReadFile(k8sDumpPath)
		if err != nil {
			return nil, nil, err
		}
		var list struct {
			Items []k8sNetDoc `json:"items"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, nil, err
		}
		vpath := "runtime/" + filepath.Base(k8sDumpPath)
		for _, it := range list.Items {
			if n, ok := k8sNetToNode(it, vpath, true); ok {
				add(n)
			}
		}
	}

	nodes := make([]model.Node, 0, len(byID))
	svcByName := map[string]model.Node{}
	for _, n := range byID {
		nodes = append(nodes, *n)
		if n.Kind == "service" {
			svcByName[n.Service] = *n
		}
	}

	var edges []model.Edge
	seen := map[string]bool{}
	for _, n := range nodes {
		if n.Kind == "ingress" && n.Identity != nil {
			for _, backend := range n.Identity.Backends {
				svc, ok := svcByName[Slug(backend)]
				if !ok {
					continue
				}
				eid := fmt.Sprintf("edge-%s-%s-http", Slug(n.ID), Slug(svc.ID))
				if seen[eid] {
					continue
				}
				seen[eid] = true
				tls := "no"
				if n.Obs.TLSVisibility {
					tls = "yes"
				}
				targetURL := ""
				if len(n.Identity.Hosts) > 0 {
					scheme := "http"
					if tls == "yes" {
						scheme = "https"
					}
					targetURL = scheme + "://" + n.Identity.Hosts[0]
				}
				ev := ""
				if len(n.SourceFiles) > 0 {
					ev = n.SourceFiles[0] + ":1"
				}
				edges = append(edges, model.Edge{
					ID: eid, Layer: "network", From: n.ID, To: svc.ID,
					Protocol: "http", Relation: "routes_to", TLS: tls, TargetURL: targetURL, Evidence: ev,
					Obs: model.Observability{Evidence: map[string]string{}},
				})
			}
		}
	}
	return nodes, edges, nil
}

func k8sNetToNode(d k8sNetDoc, source string, runtimeDump bool) (model.Node, bool) {
	if d.Metadata.Name == "" {
		return model.Node{}, false
	}
	switch d.Kind {
	case "Service", "Ingress", "NetworkPolicy", "Gateway", "HTTPRoute":
	default:
		return model.Node{}, false
	}
	kind := strings.ToLower(d.Kind)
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
		obs.TLSVisibility = true
		obs.Evidence["tls"] = source + ":1"
	}
	var ports []int
	for _, p := range d.Spec.Ports {
		if p.Port > 0 {
			ports = append(ports, p.Port)
		}
	}
	return model.Node{
		ID: fmt.Sprintf("net-%s-%s", kind, Slug(d.Metadata.Name)), Layer: "network",
		Label: fmt.Sprintf("%s %s", d.Kind, d.Metadata.Name), Service: Slug(d.Metadata.Name),
		Kind: kind, Platform: "kubernetes", Namespace: d.Metadata.Namespace, Ports: ports,
		SourceFiles: []string{source}, DiscoveredInRuntime: runtimeDump,
		Identity: &model.Identity{
			Name: Slug(d.Metadata.Name), Namespace: d.Metadata.Namespace,
			Labels: d.Metadata.Labels, Selectors: selectors, Hosts: hosts, Backends: backends,
		},
		Obs: obs,
	}, true
}
