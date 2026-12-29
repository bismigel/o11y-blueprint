package export

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/ui"
)

type StaticPayload struct {
	Blueprint *model.Blueprint `json:"blueprint"`
	Overrides *model.Overrides `json:"overrides,omitempty"`
	Snapshots []model.Snapshot `json:"snapshots,omitempty"`
	Server    bool             `json:"server"`
}

// WriteReportHTML injects window.__BLUEPRINT_DATA__ into the embedded single-file Svelte 5 UI.
func WriteReportHTML(outPath string, bp *model.Blueprint, ov *model.Overrides, snapshots []model.Snapshot) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	payload := StaticPayload{
		Blueprint: bp,
		Overrides: ov,
		Snapshots: snapshots,
		Server:    false,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// Escape </ to prevent premature </script> termination.
	safe := strings.ReplaceAll(string(b), "</", "<\\/")
	inject := fmt.Sprintf("<script>window.__BLUEPRINT_DATA__=%s;</script>", safe)

	html := ui.IndexHTML
	if idx := strings.Index(html, "</head>"); idx >= 0 {
		html = html[:idx] + inject + "\n" + html[idx:]
	} else {
		html = inject + "\n" + html
	}
	return os.WriteFile(outPath, []byte(html), 0o644)
}

// WriteGrafana writes Grafana Canvas dashboards for app, infra, and network layers.
func WriteGrafana(outDir string, bp *model.Blueprint) ([]string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var written []string
	for _, layerName := range []string{"app", "infra", "network"} {
		layer := bp.Layers[layerName]
		if layer == nil {
			continue
		}
		dash := buildGrafanaDashboard(bp, layerName, layer)
		b, err := json.MarshalIndent(dash, "", "  ")
		if err != nil {
			return nil, err
		}
		p := filepath.Join(outDir, fmt.Sprintf("grafana-%s.json", layerName))
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			return nil, err
		}
		written = append(written, p)
	}
	return written, nil
}

func buildGrafanaDashboard(bp *model.Blueprint, layerName string, layer *model.Layer) map[string]any {
	elements := make([]map[string]any, 0, len(layer.Nodes))
	edgesByFrom := map[string][]*model.Edge{}
	for _, e := range layer.Edges {
		edgesByFrom[e.From] = append(edgesByFrom[e.From], e)
	}
	for _, n := range layer.Nodes {
		conns := make([]map[string]any, 0, len(edgesByFrom[n.ID]))
		for _, e := range edgesByFrom[n.ID] {
			conns = append(conns, map[string]any{
				"source":     map[string]any{"x": 1, "y": 0},
				"target":     map[string]any{"x": -1, "y": 0},
				"targetName": e.To,
			})
		}
		elements = append(elements, map[string]any{
			"name": n.ID,
			"type": "rectangle",
			"placement": map[string]any{
				"left":   n.Pos.X,
				"top":    n.Pos.Y,
				"width":  n.Pos.W,
				"height": n.Pos.H,
			},
			"config": map[string]any{
				"text": map[string]any{"fixed": n.Label},
			},
			"connections": conns,
		})
	}

	var csvLines []string
	csvLines = append(csvLines, "gap_id,severity,phase,target,title")
	for _, g := range bp.Gaps {
		if g.Layer == layerName && !g.Dismissed {
			csvLines = append(csvLines, fmt.Sprintf("%s,%s,%d,%s,%q", g.ID, g.Severity, g.Phase, g.TargetID, g.Title))
		}
	}

	overall := 0
	if bp.Scores != nil {
		overall = bp.Scores.VerifiedScore
	}

	return map[string]any{
		"uid":           fmt.Sprintf("o11y-%s-%s", bp.Project, layerName),
		"title":         fmt.Sprintf("o11y-blueprint · %s · %s", bp.Project, strings.ToUpper(layerName)),
		"schemaVersion": 39,
		"templating": map[string]any{
			"list": []map[string]any{
				{"name": "DS_PROMETHEUS", "type": "datasource", "query": "prometheus"},
				{"name": "DS_TESTDATA", "type": "datasource", "query": "grafana-testdata-datasource"},
			},
		},
		"panels": []map[string]any{
			{
				"id":         1,
				"type":       "stat",
				"title":      "Verified Score",
				"gridPos":    map[string]any{"x": 0, "y": 0, "w": 6, "h": 4},
				"datasource": map[string]any{"uid": "${DS_TESTDATA}"},
				"targets":    []map[string]any{{"refId": "A", "scenarioId": "csv_content", "csvContent": fmt.Sprintf("score\n%d", overall)}},
			},
			{
				"id":         2,
				"type":       "canvas",
				"title":      fmt.Sprintf("%s Topology", strings.ToUpper(layerName)),
				"gridPos":    map[string]any{"x": 0, "y": 4, "w": 24, "h": 16},
				"datasource": map[string]any{"uid": "${DS_PROMETHEUS}"},
				"options": map[string]any{
					"root": map[string]any{
						"type":     "frame",
						"name":     "Element 1",
						"elements": elements,
					},
				},
			},
			{
				"id":         3,
				"type":       "table",
				"title":      "Active Gaps",
				"gridPos":    map[string]any{"x": 0, "y": 20, "w": 24, "h": 8},
				"datasource": map[string]any{"uid": "${DS_TESTDATA}"},
				"targets":    []map[string]any{{"refId": "A", "scenarioId": "csv_content", "csvContent": strings.Join(csvLines, "\n")}},
			},
		},
	}
}
