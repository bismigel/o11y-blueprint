package probes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"gopkg.in/yaml.v3"
)

type podPlacement struct {
	OwnerKind string
	OwnerName string
	Namespace string
	NodeName  string
	Evidence  string
}

type infraProbeResult struct {
	Nodes           []*model.Node
	Placements      []podPlacement
	DumpVirtualPath string
	DumpItems       int
}

var (
	nixHostRe       = regexp.MustCompile(`\bnetworking\.hostName\s*=\s*"([a-zA-Z0-9][\w.-]*)"\s*;`)
	tfResourceRe    = regexp.MustCompile(`resource\s+"(kubernetes_deployment|kubernetes_stateful_set|kubernetes_cron_job|kubernetes_daemon_set|aws_ecs_service|aws_eks_cluster|aws_instance|google_compute_instance|azurerm_linux_virtual_machine)"\s+"([^"]+)"`)
	ansibleNameRe   = regexp.MustCompile(`(?i)(?:^|/)(?:inventory|hosts)(?:[-_.][^/]*)?\.ya?ml$`)
	ansibleHintRe   = regexp.MustCompile(`(?m)^\s*ansible_(?:host|connection):`)
	rsHashSuffixRe  = regexp.MustCompile(`-[a-z0-9]{5,10}$`)
	datastoreImgRe  = regexp.MustCompile(`(?i)postgres|mysql|redis|mongo|mariadb|kafka`)
)

func probeInfra(ctx context.Context, files []SourceFile, k8sDumpPath string) (infraProbeResult, error) {
	byID := map[string]*model.Node{}
	add := func(n *model.Node) {
		if ex, ok := byID[n.ID]; ok {
			for _, sf := range n.SourceFiles {
				ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
			}
			mergeObs(&ex.Obs, &n.Obs)
			if ex.Runtime == nil {
				ex.Runtime = n.Runtime
			}
			return
		}
		byID[n.ID] = n
	}

	for _, f := range files {
		select {
		case <-ctx.Done():
			return infraProbeResult{}, ctx.Err()
		default:
		}
		lower := strings.ToLower(f.Path)

		// 1. NixOS host definitions (networking.hostName = "...";)
		if strings.HasSuffix(lower, ".nix") {
			lines := strings.Split(f.Content, "\n")
			for i, ln := range lines {
				clean := strings.SplitN(ln, "#", 2)[0]
				if m := nixHostRe.FindStringSubmatch(clean); m != nil {
					host := m[1]
					add(&model.Node{
						ID:          "infra-host-" + Slug(host),
						Layer:       "infra",
						Label:       host,
						Description: "NixOS host " + host,
						Service:     Slug(host),
						Kind:        "host",
						Zone:        "hosts",
						SourceFiles: []string{f.Path},
						Runtime:     &model.RuntimeInfo{Type: "host", Platform: "nixos", Source: fmt.Sprintf("%s:%d", f.Path, i+1)},
						Identity:    &model.Identity{Name: Slug(host), Hosts: []string{strings.ToLower(host)}},
						Obs:         model.Observability{Evidence: map[string]string{}},
					})
				}
			}
			continue
		}

		// 2. Terraform compute/workload resources
		if strings.HasSuffix(lower, ".tf") {
			for _, m := range tfResourceRe.FindAllStringSubmatchIndex(f.Content, -1) {
				rtype := f.Content[m[2]:m[3]]
				rname := f.Content[m[4]:m[5]]
				isHost := rtype == "aws_instance" || rtype == "google_compute_instance" || rtype == "azurerm_linux_virtual_machine"
				rtType := "workload"
				if isHost {
					rtType = "host"
				}
				add(&model.Node{
					ID:          fmt.Sprintf("infra-tf-%s-%s", Slug(rtype), Slug(rname)),
					Layer:       "infra",
					Label:       rtype + " " + rname,
					Description: "Terraform " + rtype + " " + rname,
					Service:     Slug(rname),
					Kind:        Slug(rtype),
					Zone:        "terraform",
					SourceFiles: []string{f.Path},
					Runtime:     &model.RuntimeInfo{Type: rtType, Platform: "terraform", Source: fmt.Sprintf("%s:%d", f.Path, LineOf(f.Content, m[0]))},
					Identity:    &model.Identity{Name: Slug(rname)},
					Obs:         model.Observability{Evidence: map[string]string{}},
				})
			}
			continue
		}

		if !strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml") {
			continue
		}

		// 3. Ansible YAML inventory hosts
		if ansibleNameRe.MatchString(f.Path) || ansibleHintRe.MatchString(f.Content) {
			for _, hn := range parseAnsibleHosts(f) {
				add(hn)
			}
		}

		// 4. Docker Compose services
		if strings.Contains(filepath.Base(lower), "compose") {
			for _, cn := range parseComposeServices(f) {
				add(cn)
			}
		}

		// 5. Kubernetes YAML workloads
		for _, kn := range parseK8sYAMLInfra(f) {
			add(kn)
		}
	}

	// Build initial node slice.
	nodes := make([]*model.Node, 0, len(byID))
	for _, n := range byID {
		nodes = append(nodes, n)
	}

	var placements []podPlacement
	var dumpVirtual string
	var dumpItems int

	// 6. Fuse --k8s-dump runtime snapshot (Deployment, StatefulSet, DaemonSet, Job, CronJob, Node, Pod, ReplicaSet).
	if k8sDumpPath != "" {
		rtNodes, rtPlacements, vpath, count, err := parseK8sDumpInfra(k8sDumpPath)
		if err != nil {
			return infraProbeResult{}, err
		}
		dumpVirtual = vpath
		dumpItems = count
		placements = rtPlacements
		nodes = fuseInfraRuntime(nodes, rtNodes)
	}

	return infraProbeResult{
		Nodes:           nodes,
		Placements:      placements,
		DumpVirtualPath: dumpVirtual,
		DumpItems:       dumpItems,
	}, nil
}

func parseAnsibleHosts(f SourceFile) []*model.Node {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil || doc == nil {
		return nil
	}
	var out []*model.Node
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		if hostsVal, ok := m["hosts"]; ok {
			if hm, ok := hostsVal.(map[string]any); ok {
				for hname, hcfg := range hm {
					if seen[hname] {
						continue
					}
					seen[hname] = true
					desc := "Ansible host " + hname
					if cm, ok := hcfg.(map[string]any); ok {
						if ip, ok := cm["ansible_host"].(string); ok && ip != "" {
							desc = fmt.Sprintf("Ansible host %s (%s)", hname, ip)
						}
					}
					out = append(out, &model.Node{
						ID:          "infra-host-" + Slug(hname),
						Layer:       "infra",
						Label:       hname,
						Description: desc,
						Service:     Slug(hname),
						Kind:        "host",
						Zone:        "hosts",
						SourceFiles: []string{f.Path},
						Runtime:     &model.RuntimeInfo{Type: "host", Platform: "ansible", Source: f.Path + ":1"},
						Identity:    &model.Identity{Name: Slug(hname), Hosts: []string{strings.ToLower(hname)}},
						Obs:         model.Observability{Evidence: map[string]string{}},
					})
				}
			}
		}
		for _, child := range m {
			walk(child)
		}
	}
	walk(doc)
	return out
}

func parseComposeServices(f SourceFile) []*model.Node {
	var doc struct {
		Services map[string]struct {
			Image       string `yaml:"image"`
			Healthcheck any    `yaml:"healthcheck"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil || len(doc.Services) == 0 {
		return nil
	}
	var out []*model.Node
	for name, svc := range doc.Services {
		obs := model.Observability{Evidence: map[string]string{}}
		if svc.Healthcheck != nil {
			obs.ReadinessProbe = true
			obs.Evidence["readiness_probe"] = f.Path + ":1"
		}
		rtType := "container"
		if datastoreImgRe.MatchString(svc.Image) {
			rtType = "datastore"
		}
		out = append(out, &model.Node{
			ID:          "infra-compose-" + Slug(name),
			Layer:       "infra",
			Label:       "Compose " + name,
			Description: "Docker Compose service " + name,
			Service:     Slug(name),
			Kind:        "compose",
			Zone:        "compose",
			SourceFiles: []string{f.Path},
			Runtime: &model.RuntimeInfo{
				Type:       rtType,
				Platform:   "compose",
				Containers: []model.ContainerInfo{{Name: name, Image: svc.Image}},
				Source:     f.Path + ":1",
			},
			Identity: &model.Identity{Name: Slug(name), Labels: map[string]string{"service": name}},
			Obs:      obs,
		})
	}
	return out
}

type k8sDoc struct {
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
	Spec struct {
		Replicas *int           `yaml:"replicas" json:"replicas"`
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
					Name           string `yaml:"name" json:"name"`
					Image          string `yaml:"image" json:"image"`
					ReadinessProbe any    `yaml:"readinessProbe" json:"readinessProbe"`
					LivenessProbe  any    `yaml:"livenessProbe" json:"livenessProbe"`
					Resources      struct {
						Limits map[string]any `yaml:"limits" json:"limits"`
					} `yaml:"resources" json:"resources"`
				} `yaml:"containers" json:"containers"`
			} `yaml:"spec" json:"spec"`
		} `yaml:"template" json:"template"`
	} `yaml:"spec" json:"spec"`
}

func parseK8sYAMLInfra(f SourceFile) []*model.Node {
	var out []*model.Node
	dec := yaml.NewDecoder(strings.NewReader(f.Content))
	for {
		var d k8sDoc
		if err := dec.Decode(&d); err != nil {
			break
		}
		if n := k8sDocToInfraNode(d, f.Path, false); n != nil {
			out = append(out, n)
		}
	}
	return out
}

func k8sDocToInfraNode(d k8sDoc, sourcePath string, runtimeDump bool) *model.Node {
	if d.Metadata.Name == "" {
		return nil
	}
	kind := d.Kind
	name := d.Metadata.Name
	ns := d.Metadata.Namespace

	if kind == "Node" {
		return &model.Node{
			ID:                  "infra-node-" + Slug(name),
			Layer:               "infra",
			Label:               name,
			Description:         "Kubernetes node " + name,
			Service:             Slug(name),
			Kind:                "node",
			Zone:                "hosts",
			SourceFiles:         []string{sourcePath},
			DiscoveredInRuntime: runtimeDump,
			Runtime:             &model.RuntimeInfo{Type: "host", Platform: "kubernetes", Source: sourcePath + ":1"},
			Identity:            &model.Identity{Name: Slug(name), Labels: d.Metadata.Labels, Hosts: []string{strings.ToLower(name)}},
			Obs:                 model.Observability{Evidence: map[string]string{}},
		}
	}

	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob":
	default:
		return nil
	}

	obs := model.Observability{Evidence: map[string]string{}}
	var containers []model.ContainerInfo
	var images []string
	for _, c := range d.Spec.Template.Spec.Containers {
		containers = append(containers, model.ContainerInfo{Name: c.Name, Image: c.Image})
		if c.Image != "" {
			images = append(images, c.Image)
		}
		if c.ReadinessProbe != nil {
			obs.ReadinessProbe = true
			obs.Evidence["readiness_probe"] = sourcePath + ":1"
		}
		if c.LivenessProbe != nil {
			obs.LivenessProbe = true
			obs.Evidence["liveness_probe"] = sourcePath + ":1"
		}
		if len(c.Resources.Limits) > 0 {
			obs.ResourceLimits = true
			obs.Evidence["resource_limits"] = sourcePath + ":1"
		}
	}
	if d.Metadata.Annotations["prometheus.io/scrape"] == "true" || d.Spec.Template.Metadata.Annotations["prometheus.io/scrape"] == "true" {
		obs.UseMetrics = true
		obs.Evidence["use_metrics"] = sourcePath + ":1"
	}

	rtType := "workload"
	if kind == "StatefulSet" && datastoreImgRe.MatchString(strings.Join(images, " ")) {
		rtType = "datastore"
	}
	reps := 0
	if d.Spec.Replicas != nil {
		reps = *d.Spec.Replicas
	}
	labels := map[string]string{}
	for k, v := range d.Spec.Template.Metadata.Labels {
		labels[k] = v
	}
	for k, v := range d.Metadata.Labels {
		labels[k] = v
	}

	rt := &model.RuntimeInfo{
		Type:       rtType,
		Platform:   "kubernetes",
		Containers: containers,
		Replicas:   reps,
		Source:     sourcePath + ":1",
	}
	if d.Spec.Template.Spec.NodeName != "" {
		rt.Placement = &model.Placement{Label: d.Spec.Template.Spec.NodeName, Source: sourcePath + ":1"}
	}

	selectors := map[string]string{}
	if ml, ok := d.Spec.Selector["matchLabels"].(map[string]any); ok {
		for k, v := range ml {
			if s, ok := v.(string); ok {
				selectors[k] = s
			}
		}
	}
	return &model.Node{
		ID:                  fmt.Sprintf("infra-%s-%s", strings.ToLower(kind), Slug(name)),
		Layer:               "infra",
		Label:               fmt.Sprintf("%s %s", kind, name),
		Description:         fmt.Sprintf("%s workload %s", kind, name),
		Service:             Slug(name),
		Kind:                strings.ToLower(kind),
		Zone:                nsOrDefault(ns),
		SourceFiles:         []string{sourcePath},
		DiscoveredInRuntime: runtimeDump,
		Runtime:             rt,
		Identity: &model.Identity{
			Name:      Slug(name),
			Namespace: ns,
			Labels:    labels,
			Images:    images,
			Selectors: selectors,
		},
		Obs: obs,
	}
}

func parseK8sDumpInfra(path string) ([]*model.Node, []podPlacement, string, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, "", 0, fmt.Errorf("read k8s-dump %s: %w", filepath.Base(path), err)
	}
	var list struct {
		Kind  string   `json:"kind"`
		Items []k8sDoc `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, nil, "", 0, fmt.Errorf("parse k8s-dump %s: %w", filepath.Base(path), err)
	}
	vpath := "runtime/" + filepath.Base(path)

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

	var nodes []*model.Node
	var placements []podPlacement
	for _, it := range list.Items {
		if it.Kind == "Pod" {
			if it.Spec.NodeName == "" || len(it.Metadata.OwnerReferences) == 0 {
				continue
			}
			ref := it.Metadata.OwnerReferences[0]
			ownerKind := strings.ToLower(ref.Kind)
			ownerName := ref.Name
			if ref.Kind == "ReplicaSet" {
				ownerKind = "deployment"
				if dep, ok := rsOwner[it.Metadata.Namespace+":"+ref.Name]; ok {
					ownerName = dep
				} else {
					ownerName = rsHashSuffixRe.ReplaceAllString(ref.Name, "")
				}
			}
			placements = append(placements, podPlacement{
				OwnerKind: ownerKind,
				OwnerName: Slug(ownerName),
				Namespace: it.Metadata.Namespace,
				NodeName:  it.Spec.NodeName,
				Evidence:  vpath + ":1",
			})
			continue
		}
		if n := k8sDocToInfraNode(it, vpath, true); n != nil {
			nodes = append(nodes, n)
		}
	}
	return nodes, placements, vpath, len(list.Items), nil
}

func fuseInfraRuntime(base, rt []*model.Node) []*model.Node {
	for _, rn := range rt {
		var ex *model.Node
		if rn.Runtime != nil && rn.Runtime.Type == "host" {
			for _, b := range base {
				if b.Runtime != nil && b.Runtime.Type == "host" && b.Service == rn.Service {
					ex = b
					break
				}
			}
		}
		if ex == nil {
			for _, b := range base {
				if b.ID == rn.ID {
					ex = b
					break
				}
			}
		}
		if ex == nil {
			base = append(base, rn)
			continue
		}
		for _, sf := range rn.SourceFiles {
			ex.SourceFiles = appendUnique(ex.SourceFiles, sf)
		}
		mergeObs(&ex.Obs, &rn.Obs)
		if ex.Runtime == nil {
			ex.Runtime = rn.Runtime
		}
	}
	return base
}

func applyPlacements(nodes []*model.Node, placements []podPlacement) {
	if len(placements) == 0 {
		return
	}
	hostByName := map[string]*model.Node{}
	for _, n := range nodes {
		if n.Runtime != nil && n.Runtime.Type == "host" {
			hostByName[n.Service] = n
			hostByName[strings.ToLower(n.Label)] = n
		}
	}
	for _, n := range nodes {
		var matched []podPlacement
		ns := ""
		if n.Identity != nil {
			ns = n.Identity.Namespace
		}
		for _, p := range placements {
			if p.OwnerKind == n.Kind && p.OwnerName == n.Service && (p.Namespace == "" || ns == "" || p.Namespace == ns) {
				matched = append(matched, p)
			}
		}
		if len(matched) == 0 {
			continue
		}
		nodeSet := map[string]bool{}
		var hostNames []string
		for _, p := range matched {
			if !nodeSet[p.NodeName] {
				nodeSet[p.NodeName] = true
				hostNames = append(hostNames, p.NodeName)
			}
		}
		sort.Strings(hostNames)
		if n.Runtime != nil {
			n.Runtime.Placement = &model.Placement{Label: strings.Join(hostNames, ", "), Source: matched[0].Evidence}
		}
		for _, hn := range hostNames {
			if h, ok := hostByName[Slug(hn)]; ok {
				n.RunsOn = appendUnique(n.RunsOn, h.ID)
			} else if h, ok := hostByName[strings.ToLower(hn)]; ok {
				n.RunsOn = appendUnique(n.RunsOn, h.ID)
			}
		}
	}
}

func mergeObs(dst, src *model.Observability) {
	if dst.Evidence == nil {
		dst.Evidence = map[string]string{}
	}
	if src.ReadinessProbe && !dst.ReadinessProbe {
		dst.ReadinessProbe = true
		dst.Evidence["readiness_probe"] = src.Evidence["readiness_probe"]
	}
	if src.LivenessProbe && !dst.LivenessProbe {
		dst.LivenessProbe = true
		dst.Evidence["liveness_probe"] = src.Evidence["liveness_probe"]
	}
	if src.ResourceLimits && !dst.ResourceLimits {
		dst.ResourceLimits = true
		dst.Evidence["resource_limits"] = src.Evidence["resource_limits"]
	}
	if src.UseMetrics && !dst.UseMetrics {
		dst.UseMetrics = true
		dst.Evidence["use_metrics"] = src.Evidence["use_metrics"]
	}
}

func nsOrDefault(ns string) string {
	if ns == "" {
		return "default"
	}
	return ns
}
