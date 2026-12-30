package probes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"gopkg.in/yaml.v3"
)

var (
	nixHostRe       = regexp.MustCompile(`\bnetworking\.hostName\s*=\s*"([a-zA-Z0-9][\w.-]*)"\s*;`)
	nixIPRe         = regexp.MustCompile(`\baddress\s*=\s*(?:\[\s*)?"(\d{1,3}(?:\.\d{1,3}){3})(?:/\d+)?"`)
	nixNodeIPRe     = regexp.MustCompile(`--(?:node-ip|advertise-address)=(\d{1,3}(?:\.\d{1,3}){3})`)
	tfResourceRe    = regexp.MustCompile(`resource\s+"(kubernetes_deployment|kubernetes_stateful_set|aws_ecs_service|aws_instance|aws_lb|aws_alb|aws_lb_target_group|aws_db_instance|aws_rds_cluster|aws_elasticache_cluster|aws_sqs_queue|aws_ecs_cluster|google_compute_instance|google_sql_database_instance|google_container_cluster|azurerm_linux_virtual_machine)"\s+"([^"]+)"`)
	ansibleNameRe   = regexp.MustCompile(`(?i)(?:^|/)(?:inventory|hosts)(?:[-_.][^/]*)?\.ya?ml$`)
	ansibleHintRe   = regexp.MustCompile(`(?m)^\s*ansible_(?:host|connection):`)
	rsHashSuffixRe  = regexp.MustCompile(`-[a-z0-9]{5,10}$`)
	datastoreImgRe  = regexp.MustCompile(`(?i)postgres|mysql|redis|mongo|mariadb|kafka`)
	envHostPortRe   = regexp.MustCompile(`^(?:https?://)?([a-zA-Z0-9][a-zA-Z0-9.-]*):(\d+)(?:/.*)?$`)
	o11yCollectorRe = regexp.MustCompile(`(?i)otel-collector|otel-logs|opentelemetry-?collector|victoriametrics|victorialogs|victoria-traces|vmalert|grafana|prometheus|tempo|jaeger|loki|fluent-bit|promtail|alloy|blackbox-exporter|kube-state-metrics|node-exporter`)
)

type k8sInfraDoc struct {
	Kind     string `yaml:"kind" json:"kind"`
	Metadata struct {
		Name            string            `yaml:"name" json:"name"`
		Namespace       string            `yaml:"namespace" json:"namespace"`
		Labels          map[string]string `yaml:"labels" json:"labels"`
		Annotations     map[string]string `yaml:"annotations" json:"annotations"`
		OwnerReferences []struct {
			Kind string `yaml:"kind" json:"kind"`
			Name string `yaml:"name" json:"name"`
		} `yaml:"ownerReferences" json:"ownerReferences"`
	} `yaml:"metadata" json:"metadata"`
	Status struct {
		Addresses []struct {
			Type    string `yaml:"type" json:"type"`
			Address string `yaml:"address" json:"address"`
		} `yaml:"addresses" json:"addresses"`
	} `yaml:"status" json:"status"`
	Spec struct {
		NodeName string         `yaml:"nodeName" json:"nodeName"`
		Selector map[string]any `yaml:"selector" json:"selector"`
		Template struct {
			Metadata struct {
				Labels      map[string]string `yaml:"labels" json:"labels"`
				Annotations map[string]string `yaml:"annotations" json:"annotations"`
			} `yaml:"metadata" json:"metadata"`
			Spec struct {
				NodeName   string `yaml:"nodeName" json:"nodeName"`
				Containers []struct {
					Name  string `yaml:"name" json:"name"`
					Image string `yaml:"image" json:"image"`
					Ports []struct {
						ContainerPort int `yaml:"containerPort" json:"containerPort"`
					} `yaml:"ports" json:"ports"`
					Env []struct {
						Name  string `yaml:"name" json:"name"`
						Value string `yaml:"value" json:"value"`
					} `yaml:"env" json:"env"`
					ReadinessProbe any `yaml:"readinessProbe" json:"readinessProbe"`
					LivenessProbe  any `yaml:"livenessProbe" json:"livenessProbe"`
					Resources      struct {
						Limits map[string]any `yaml:"limits" json:"limits"`
					} `yaml:"resources" json:"resources"`
				} `yaml:"containers" json:"containers"`
			} `yaml:"spec" json:"spec"`
		} `yaml:"template" json:"template"`
	} `yaml:"spec" json:"spec"`
}

func probeInfra(ctx context.Context, project string, files []SourceFile, k8sDumpPath string) ([]model.Node, []PodPlacement, []AppCall, error) {
	byID := map[string]*model.Node{}
	var envCalls []AppCall
	envCallSeen := map[string]bool{}
	add := func(n model.Node) {
		if n.RuntimeType == "host" {
			for _, ex := range byID {
				if ex.RuntimeType == "host" && ex.Service == n.Service {
					if ex.IP == "" && n.IP != "" {
						ex.IP = n.IP
					}
					if n.DiscoveredInRuntime {
						ex.DiscoveredInRuntime = true
					}
					for _, sf := range n.SourceFiles {
						ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
					}
					return
				}
			}
		}
		if ex, ok := byID[n.ID]; ok {
			if ex.IP == "" && n.IP != "" {
				ex.IP = n.IP
			}
			if ex.HostPlacement == "" && n.HostPlacement != "" {
				ex.HostPlacement = n.HostPlacement
			}
			if n.DiscoveredInRuntime {
				ex.DiscoveredInRuntime = true
			}
			for _, p := range n.Ports {
				has := false
				for _, ep := range ex.Ports {
					if ep == p {
						has = true
						break
					}
				}
				if !has {
					ex.Ports = append(ex.Ports, p)
				}
			}
			if n.Obs.OTelWired {
				ex.Obs.OTelWired = true
			}
			for _, sf := range n.SourceFiles {
				ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
			}
			if n.Obs.ReadinessProbe {
				ex.Obs.ReadinessProbe = true
			}
			if n.Obs.LivenessProbe {
				ex.Obs.LivenessProbe = true
			}
			if n.Obs.ResourceLimits {
				ex.Obs.ResourceLimits = true
			}
			if n.Obs.InfraMetrics {
				ex.Obs.InfraMetrics = true
			}
			return
		}
		cp := n
		byID[n.ID] = &cp
	}

	for _, f := range files {
		select {
		case <-ctx.Done():
			return nil, nil, nil, ctx.Err()
		default:
		}
		lower := strings.ToLower(f.Path)

		// NixOS hosts (with IP extraction)
		if strings.HasSuffix(lower, ".nix") {
			hostIP := ""
			if ipm := nixIPRe.FindStringSubmatch(f.Content); ipm != nil {
				hostIP = ipm[1]
			} else if ipm := nixNodeIPRe.FindStringSubmatch(f.Content); ipm != nil {
				hostIP = ipm[1]
			}
			for _, ln := range strings.Split(f.Content, "\n") {
				clean := strings.SplitN(ln, "#", 2)[0]
				if m := nixHostRe.FindStringSubmatch(clean); m != nil {
					host := m[1]
					add(model.Node{
						ID: "infra-host-" + Slug(host), Layer: "infra", Label: host,
						Service: Slug(host), Kind: "host", Platform: "nixos", RuntimeType: "host",
						IP: hostIP, SourceFiles: []string{f.Path},
						Identity: &model.Identity{Name: Slug(host), Hosts: []string{strings.ToLower(host)}},
						Obs:      model.Observability{Evidence: map[string]string{}},
					})
				}
			}
			continue
		}

		// Terraform compute/workload
		if strings.HasSuffix(lower, ".tf") {
			for _, m := range tfResourceRe.FindAllStringSubmatchIndex(f.Content, -1) {
				rt := f.Content[m[2]:m[3]]
				rn := f.Content[m[4]:m[5]]
				rType := "workload"
				if rt == "aws_instance" || rt == "google_compute_instance" || rt == "azurerm_linux_virtual_machine" {
					rType = "host"
				}
				if rt == "aws_db_instance" || rt == "aws_rds_cluster" || rt == "aws_elasticache_cluster" || rt == "google_sql_database_instance" {
					rType = "datastore"
				}
				add(model.Node{
					ID: fmt.Sprintf("infra-tf-%s-%s", Slug(rt), Slug(rn)), Layer: "infra", Label: rt + " " + rn,
					Service: Slug(rn), Kind: Slug(rt), Platform: "terraform", RuntimeType: rType,
					SourceFiles: []string{f.Path},
					Identity:    &model.Identity{Name: Slug(rn)},
					Obs:         model.Observability{Evidence: map[string]string{}},
				})
			}
			continue
		}

		if !strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml") {
			continue
		}

		// Ansible YAML inventory
		if ansibleNameRe.MatchString(f.Path) || ansibleHintRe.MatchString(f.Content) {
			for _, hn := range parseAnsibleHosts(f) {
				add(hn)
			}
		}

		// Docker Compose
		if strings.Contains(filepath.Base(lower), "compose") {
			cnodes, ccalls := parseCompose(f)
			for _, cn := range cnodes {
				add(cn)
			}
			for _, c := range ccalls {
				key := c.From + "->" + c.Dest + ":" + c.Protocol
				if !envCallSeen[key] {
					envCallSeen[key] = true
					envCalls = append(envCalls, c)
				}
			}
		}

		// K8s YAML (for external iac/ monorepos, keep only project-matching workloads or o11y collectors)
		isExternal := strings.HasPrefix(f.Path, "iac/")
		dec := yaml.NewDecoder(strings.NewReader(f.Content))
		for {
			var d k8sInfraDoc
			if err := dec.Decode(&d); err != nil {
				break
			}
			if n, calls, ok := k8sInfraToNode(d, f.Path, false); ok {
				if isExternal && !inExternalScope(project, n) {
					continue
				}
				add(n)
				for _, c := range calls {
					key := c.From + "->" + c.Dest + ":" + c.Protocol
					if !envCallSeen[key] {
						envCallSeen[key] = true
						envCalls = append(envCalls, c)
					}
				}
			}
		}
	}

	var placements []PodPlacement
	if k8sDumpPath != "" {
		b, err := os.ReadFile(k8sDumpPath)
		if err != nil {
			return nil, nil, nil, err
		}
		var list struct {
			Items []k8sInfraDoc `json:"items"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, nil, nil, fmt.Errorf("parse k8s-dump: %w", err)
		}
		vpath := "runtime/" + filepath.Base(k8sDumpPath)
		rsOwner := map[string]string{}
		for _, it := range list.Items {
			if it.Kind == "ReplicaSet" {
				for _, ref := range it.Metadata.OwnerReferences {
					if ref.Kind == "Deployment" && ref.Name != "" {
						rsOwner[it.Metadata.Namespace+":"+it.Metadata.Name] = ref.Name
					}
				}
			}
		}
		for _, it := range list.Items {
			if it.Kind == "Pod" && it.Spec.NodeName != "" && len(it.Metadata.OwnerReferences) > 0 {
				ref := it.Metadata.OwnerReferences[0]
				okind := strings.ToLower(ref.Kind)
				oname := ref.Name
				if ref.Kind == "ReplicaSet" {
					okind = "deployment"
					if dep, ok := rsOwner[it.Metadata.Namespace+":"+ref.Name]; ok {
						oname = dep
					} else {
						oname = rsHashSuffixRe.ReplaceAllString(ref.Name, "")
					}
				}
				placements = append(placements, PodPlacement{
					OwnerKind: okind, OwnerName: Slug(oname), Namespace: it.Metadata.Namespace,
					NodeName: it.Spec.NodeName, Evidence: vpath + ":1",
				})
				continue
			}
			if n, calls, ok := k8sInfraToNode(it, vpath, true); ok {
				add(n)
				for _, c := range calls {
					key := c.From + "->" + c.Dest + ":" + c.Protocol
					if !envCallSeen[key] {
						envCallSeen[key] = true
						envCalls = append(envCalls, c)
					}
				}
			}
		}
	}

	out := make([]model.Node, 0, len(byID))
	for _, n := range byID {
		out = append(out, *n)
	}
	return out, placements, envCalls, nil
}

func k8sInfraToNode(d k8sInfraDoc, source string, runtimeDump bool) (model.Node, []AppCall, bool) {
	if d.Metadata.Name == "" {
		return model.Node{}, nil, false
	}
	if d.Kind == "Node" {
		nodeIP := ""
		for _, addr := range d.Status.Addresses {
			if addr.Type == "InternalIP" || nodeIP == "" {
				nodeIP = addr.Address
			}
		}
		return model.Node{
			ID: "infra-node-" + Slug(d.Metadata.Name), Layer: "infra", Label: d.Metadata.Name,
			Service: Slug(d.Metadata.Name), Kind: "node", Platform: "kubernetes", RuntimeType: "host",
			IP: nodeIP, SourceFiles: []string{source}, DiscoveredInRuntime: runtimeDump,
			Identity: &model.Identity{Name: Slug(d.Metadata.Name), Labels: d.Metadata.Labels, Hosts: []string{strings.ToLower(d.Metadata.Name)}},
			Obs:      model.Observability{Evidence: map[string]string{}},
		}, nil, true
	}
	switch d.Kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "OpenTelemetryCollector":
	default:
		return model.Node{}, nil, false
	}

	obs := model.Observability{Evidence: map[string]string{}}
	var images []string
	var ports []int
	var envCalls []AppCall
	portSeen := map[int]bool{}
	svcSlug := Slug(d.Metadata.Name)
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Image != "" {
			images = append(images, c.Image)
		}
		for _, p := range c.Ports {
			if p.ContainerPort > 0 && !portSeen[p.ContainerPort] {
				portSeen[p.ContainerPort] = true
				ports = append(ports, p.ContainerPort)
			}
		}
		hasSampling := false
		for _, env := range c.Env {
			ename := strings.ToUpper(env.Name)
			eval := strings.TrimSpace(env.Value)
			if IsOTelEnv(ename, eval) {
				obs.OTelWired = true
				obs.Evidence["otel_wiring"] = source + ":1"
			}
			if IsOTelSamplingEnv(ename, eval) {
				hasSampling = true
			}
			if eval != "" && (strings.HasSuffix(ename, "_ADDR") || strings.HasSuffix(ename, "_URL") || strings.HasSuffix(ename, "_HOST") || strings.HasSuffix(ename, "_ENDPOINT")) && !strings.Contains(ename, "COLLECTOR") && !strings.Contains(ename, "OTLP") {
				for _, part := range strings.Split(eval, ",") {
					part = strings.TrimSpace(part)
					if m := envHostPortRe.FindStringSubmatch(part); m != nil {
						host := strings.ToLower(m[1])
						port := m[2]
						if strings.Contains(host, ".") {
							host = strings.SplitN(host, ".", 2)[0]
						}
						dest := Slug(host)
						if dest == "" || dest == svcSlug || ignoreHostRe.MatchString(host) {
							continue
						}
						proto := "grpc"
						if strings.HasPrefix(strings.ToLower(part), "https://") {
							proto = "https"
						} else if strings.HasPrefix(strings.ToLower(part), "http://") {
							proto = "http"
						} else if port == "6379" || strings.Contains(ename, "REDIS") {
							proto = "redis"
						} else if port == "5432" || strings.Contains(ename, "POSTGRES") {
							proto = "postgres"
						}
						tlsMode := "no"
						if proto == "https" {
							tlsMode = "yes"
						}
						envCalls = append(envCalls, AppCall{
							From: svcSlug, Dest: dest, Protocol: proto, TLS: tlsMode,
							TargetURL: part, Evidence: source + ":1",
						})
					}
				}
			}
		}
		if c.ReadinessProbe != nil {
			obs.ReadinessProbe = true
			obs.Evidence["readiness_probe"] = source + ":1"
		}
		if obs.OTelWired {
			if hasSampling {
				obs.Evidence["otel_sampling"] = "explicit"
			} else if obs.Evidence["otel_sampling"] != "explicit" {
				obs.Evidence["otel_sampling"] = "missing_sampling_ratio"
			}
		}
		if c.LivenessProbe != nil {
			obs.LivenessProbe = true
			obs.Evidence["liveness_probe"] = source + ":1"
		}
		if len(c.Resources.Limits) > 0 {
			obs.ResourceLimits = true
			obs.Evidence["resource_limits"] = source + ":1"
		}
	}
	for k := range d.Spec.Template.Metadata.Annotations {
		if strings.HasPrefix(k, "instrumentation.opentelemetry.io/inject") {
			obs.OTelWired = true
			obs.Evidence["otel_wiring"] = source + ":1"
		}
	}
	if d.Metadata.Annotations["prometheus.io/scrape"] == "true" || d.Spec.Template.Metadata.Annotations["prometheus.io/scrape"] == "true" {
		obs.InfraMetrics = true
		obs.Evidence["infra_metrics"] = source + ":1"
	}
	imgJoined := strings.Join(images, " ")
	rtType := "workload"
	if d.Kind == "OpenTelemetryCollector" || o11yCollectorRe.MatchString(d.Metadata.Name) || o11yCollectorRe.MatchString(imgJoined) {
		rtType = "collector"
		obs.Evidence["melt_component"] = meltComponentRole(d.Metadata.Name + " " + imgJoined)
	} else if d.Kind == "StatefulSet" && datastoreImgRe.MatchString(imgJoined) {
		rtType = "datastore"
	}
	labels := map[string]string{}
	for k, v := range d.Spec.Template.Metadata.Labels {
		labels[k] = v
	}
	for k, v := range d.Metadata.Labels {
		labels[k] = v
	}
	return model.Node{
		ID:                  fmt.Sprintf("infra-%s-%s", strings.ToLower(d.Kind), Slug(d.Metadata.Name)),
		Layer:               "infra",
		Label:               fmt.Sprintf("%s %s", d.Kind, d.Metadata.Name),
		Service:             Slug(d.Metadata.Name),
		Kind:                strings.ToLower(d.Kind),
		Platform:            "kubernetes",
		RuntimeType:         rtType,
		Namespace:           d.Metadata.Namespace,
		Ports:               ports,
		HostPlacement:       d.Spec.Template.Spec.NodeName,
		SourceFiles:         []string{source},
		DiscoveredInRuntime: runtimeDump,
		Identity:            &model.Identity{Name: Slug(d.Metadata.Name), Namespace: d.Metadata.Namespace, Labels: labels, Images: images},
		Obs:                 obs,
	}, envCalls, true
}

func meltComponentRole(s string) string {
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "otel-logs") || strings.Contains(low, "victorialogs") || strings.Contains(low, "loki") || strings.Contains(low, "fluent") || strings.Contains(low, "promtail"):
		return "Logs"
	case strings.Contains(low, "victoria-traces") || strings.Contains(low, "tempo") || strings.Contains(low, "jaeger"):
		return "Traces"
	case strings.Contains(low, "vmalert") || strings.Contains(low, "alertmanager"):
		return "Events / Alerts"
	case strings.Contains(low, "otel") || strings.Contains(low, "opentelemetry") || strings.Contains(low, "alloy"):
		return "M+L+T · OTel Collector"
	case strings.Contains(low, "victoriametrics") || strings.Contains(low, "prometheus") || strings.Contains(low, "exporter") || strings.Contains(low, "kube-state"):
		return "Metrics"
	case strings.Contains(low, "grafana"):
		return "Dashboards"
	default:
		return "Observability"
	}
}

func inExternalScope(project string, n model.Node) bool {
	if n.RuntimeType == "host" || n.RuntimeType == "collector" {
		return true
	}
	p := Slug(project)
	if p == "" {
		return true
	}
	// If it comes from a small dedicated repo (e.g. infra-repo), keep it; if it's a multi-app gitops repo, scope by project/namespace.
	if len(n.SourceFiles) > 0 && strings.Contains(n.SourceFiles[0], "infra-repo") {
		return true
	}
	if strings.Contains(Slug(n.Namespace), p) || strings.Contains(n.Service, p) {
		return true
	}
	if n.Identity != nil {
		for _, v := range n.Identity.Labels {
			if strings.Contains(Slug(v), p) {
				return true
			}
		}
	}
	return false
}

func parseAnsibleHosts(f SourceFile) []model.Node {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil || doc == nil {
		return nil
	}
	var out []model.Node
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		if hm, ok := m["hosts"].(map[string]any); ok {
			for hname, hcfg := range hm {
				if seen[hname] {
					continue
				}
				seen[hname] = true
				ip := ""
				if cm, ok := hcfg.(map[string]any); ok {
					if ah, ok := cm["ansible_host"].(string); ok {
						ip = ah
					}
				}
				out = append(out, model.Node{
					ID: "infra-host-" + Slug(hname), Layer: "infra", Label: hname,
					Service: Slug(hname), Kind: "host", Platform: "ansible", RuntimeType: "host",
					IP: ip, SourceFiles: []string{f.Path},
					Identity: &model.Identity{Name: Slug(hname), Hosts: []string{strings.ToLower(hname)}},
					Obs:      model.Observability{Evidence: map[string]string{}},
				})
			}
		}
		for _, child := range m {
			walk(child)
		}
	}
	walk(doc)
	return out
}

func parseCompose(f SourceFile) ([]model.Node, []AppCall) {
	var doc struct {
		Services map[string]struct {
			Image       string `yaml:"image"`
			Healthcheck any    `yaml:"healthcheck"`
			Ports       []any  `yaml:"ports"`
			DependsOn   any    `yaml:"depends_on"`
			Environment any    `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil {
		return nil, nil
	}
	var out []model.Node
	var calls []AppCall
	for name, svc := range doc.Services {
		obs := model.Observability{Evidence: map[string]string{}}
		if svc.Healthcheck != nil {
			obs.ReadinessProbe = true
		}
		rt := "container"
		if o11yCollectorRe.MatchString(name) || o11yCollectorRe.MatchString(svc.Image) {
			rt = "collector"
			obs.Evidence["melt_component"] = meltComponentRole(name + " " + svc.Image)
		} else if datastoreImgRe.MatchString(svc.Image) || strings.Contains(strings.ToLower(svc.Image), "valkey") {
			rt = "datastore"
		}
		var ports []int
		portSeen := map[int]bool{}
		for _, p := range svc.Ports {
			if port, ok := composePort(p); ok && port > 0 && !portSeen[port] {
				portSeen[port] = true
				ports = append(ports, port)
			}
		}
		svcSlug := Slug(name)
		for _, kv := range composeEnv(svc.Environment) {
			ename := strings.ToUpper(kv[0])
			eval := strings.TrimSpace(kv[1])
			if IsOTelEnv(ename, eval) {
				obs.OTelWired = true
				obs.Evidence["otel_wiring"] = f.Path + ":1"
			}
			if eval != "" && (strings.HasSuffix(ename, "_ADDR") || strings.HasSuffix(ename, "_URL") || strings.HasSuffix(ename, "_HOST") || strings.HasSuffix(ename, "_ENDPOINT")) && !strings.Contains(ename, "COLLECTOR") && !strings.Contains(ename, "OTLP") {
				for _, part := range strings.Split(eval, ",") {
					part = strings.TrimSpace(part)
					if m := envHostPortRe.FindStringSubmatch(part); m != nil {
						host := strings.ToLower(m[1])
						port := m[2]
						if strings.Contains(host, ".") {
							host = strings.SplitN(host, ".", 2)[0]
						}
						dest := Slug(host)
						if dest == "" || dest == svcSlug || ignoreHostRe.MatchString(host) {
							continue
						}
						proto := "grpc"
						if strings.HasPrefix(strings.ToLower(part), "https://") {
							proto = "https"
						} else if strings.HasPrefix(strings.ToLower(part), "http://") {
							proto = "http"
						} else if port == "6379" || strings.Contains(ename, "REDIS") {
							proto = "redis"
						} else if port == "5432" || strings.Contains(ename, "POSTGRES") {
							proto = "postgres"
						}
						tlsMode := "no"
						if proto == "https" {
							tlsMode = "yes"
						}
						calls = append(calls, AppCall{
							From: svcSlug, Dest: dest, Protocol: proto, TLS: tlsMode,
							TargetURL: part, Evidence: f.Path + ":1",
						})
					}
				}
			}
		}
		for _, dep := range composeDependsOn(svc.DependsOn) {
			if o11yCollectorRe.MatchString(dep) {
				continue
			}
			low := strings.ToLower(dep)
			proto := "http"
			if strings.Contains(low, "redis") || strings.Contains(low, "valkey") || strings.Contains(low, "cache") {
				proto = "redis"
			} else if strings.Contains(low, "postgres") || strings.Contains(low, "db") {
				proto = "postgres"
			}
			calls = append(calls, AppCall{
				From: svcSlug, Dest: Slug(dep), Protocol: proto, TLS: "no",
				Evidence: f.Path + ":1",
			})
		}
		identity := &model.Identity{Name: svcSlug}
		if svc.Image != "" {
			identity.Images = []string{svc.Image}
		}
		out = append(out, model.Node{
			ID: "infra-compose-" + svcSlug, Layer: "infra", Label: "Compose " + name,
			Service: svcSlug, Kind: "compose", Platform: "compose", RuntimeType: rt,
			Ports: ports, SourceFiles: []string{f.Path},
			Identity: identity,
			Obs:      obs,
		})
	}
	return out, calls
}

// composePort extracts the container port from a compose ports entry: string
// forms "8080:8080", "127.0.0.1:5432:5432", "6379" (optionally suffixed with
// /tcp or /udp), or a map form with a "target" key.
func composePort(p any) (int, bool) {
	switch v := p.(type) {
	case string:
		s := strings.TrimSpace(v)
		if i := strings.Index(s, "/"); i >= 0 {
			s = s[:i]
		}
		if i := strings.LastIndex(s, ":"); i >= 0 {
			s = s[i+1:]
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, false
		}
		return n, true
	case map[string]any:
		switch t := v["target"].(type) {
		case int:
			return t, true
		case string:
			n, err := strconv.Atoi(t)
			if err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// composeEnv normalizes a compose environment entry (map or "KEY=VALUE" list)
// into sorted key/value pairs.
func composeEnv(env any) [][2]string {
	var out [][2]string
	switch v := env.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s := ""
			switch t := v[k].(type) {
			case string:
				s = t
			case nil:
			default:
				s = fmt.Sprintf("%v", t)
			}
			out = append(out, [2]string{k, s})
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if i := strings.Index(s, "="); i >= 0 {
					out = append(out, [2]string{s[:i], s[i+1:]})
				} else {
					out = append(out, [2]string{s, ""})
				}
			}
		}
	}
	return out
}

// composeDependsOn normalizes depends_on (list of service names or a map
// keyed by service name) into service names.
func composeDependsOn(dep any) []string {
	var out []string
	switch v := dep.(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case map[string]any:
		for k := range v {
			out = append(out, k)
		}
		sort.Strings(out)
	}
	return out
}

// IsOTelEnv reports whether an environment variable name/value pair configures
// OpenTelemetry or vendor-native OTLP trace export (e.g. Ory Kratos TRACING_PROVIDERS_OTLP_*).
func IsOTelEnv(name, val string) bool {
	ename := strings.ToUpper(strings.TrimSpace(name))
	eval := strings.TrimSpace(val)
	switch ename {
	case "OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_SERVICE_NAME",
		"COLLECTOR_SERVICE_ADDR",
		"TRACING_PROVIDERS_OTLP_SERVER_URL",
		"TRACING_PROVIDERS_OTLP_ENDPOINT":
		return true
	case "ENABLE_TRACING":
		return eval == "1" || strings.EqualFold(eval, "true")
	case "TRACING_PROVIDER":
		return strings.EqualFold(eval, "otel") || strings.EqualFold(eval, "otlp")
	}
	if strings.Contains(ename, "OTLP") && (strings.HasSuffix(ename, "_ENDPOINT") || strings.HasSuffix(ename, "_URL")) {
		return true
	}
	return false
}

// IsOTelSamplingEnv reports whether an env var explicitly configures trace sampling.
func IsOTelSamplingEnv(name, val string) bool {
	ename := strings.ToUpper(strings.TrimSpace(name))
	if strings.TrimSpace(val) == "" {
		return false
	}
	switch ename {
	case "OTEL_TRACES_SAMPLER",
		"OTEL_TRACES_SAMPLER_ARG",
		"TRACING_PROVIDERS_OTLP_SAMPLING_SAMPLING_RATIO",
		"TRACING_SAMPLING_RATIO":
		return true
	}
	return strings.Contains(ename, "SAMPL") && (strings.Contains(ename, "OTEL") || strings.Contains(ename, "TRAC"))
}
