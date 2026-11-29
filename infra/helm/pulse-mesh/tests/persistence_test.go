package chart_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
)

func TestPersistenceSwitchKeepsDeploymentAndClaimConsistent(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			values := map[string]any{
				"Release": map[string]any{"Name": "test"},
				"Values": map[string]any{
					"replicaCount":       1,
					"image":              map[string]any{"repository": "pulse-mesh/cloud", "tag": "0.1.0", "pullPolicy": "IfNotPresent"},
					"service":            map[string]any{"type": "ClusterIP", "port": 80, "targetPort": 8080},
					"persistence":        map[string]any{"enabled": enabled, "size": "1Gi", "storageClass": ""},
					"podSecurityContext": map[string]any{}, "resources": map[string]any{},
				},
			}
			render := func(name string) string {
				t.Helper()
				source, err := os.ReadFile(filepath.Join("..", "templates", name))
				if err != nil {
					t.Fatal(err)
				}
				// Stub only the unchanged YAML formatting functions; Go evaluates the actual conditions.
				functions := template.FuncMap{
					"toYaml":  func(any) string { return "{}" },
					"nindent": func(count int, text string) string { return "\n" + strings.Repeat(" ", count) + text },
				}
				parsed, err := template.New(name).Option("missingkey=error").Funcs(functions).Parse(string(source))
				if err != nil {
					t.Fatal(err)
				}
				var output bytes.Buffer
				if err := parsed.Execute(&output, values); err != nil {
					t.Fatal(err)
				}
				return output.String()
			}
			deployment, claim := render("deployment.yaml"), render("pvc.yaml")
			for _, marker := range []string{"name: PULSE_DATA_DIR", "volumeMounts:", "volumes:", "persistentVolumeClaim:", "claimName: test-cloud-data"} {
				if strings.Contains(deployment, marker) != enabled {
					t.Errorf("persistence=%v: deployment marker %q inconsistent with PVC", enabled, marker)
				}
			}
			if enabled {
				if !strings.Contains(claim, "kind: PersistentVolumeClaim") || !strings.Contains(claim, "name: test-cloud-data") {
					t.Fatalf("missing named claim: %s", claim)
				}
			} else if strings.TrimSpace(claim) != "" {
				t.Fatalf("disabled persistence rendered a claim: %s", claim)
			}
			for _, marker := range []string{"name: PULSE_AI_URL", "http://test-ai:8000", "path: /health/ready", "path: /health/live"} {
				if !strings.Contains(deployment, marker) {
					t.Errorf("persistence=%v lost %q", enabled, marker)
				}
			}
			for _, port := range []int{8080, 9090} {
				values["Values"].(map[string]any)["service"].(map[string]any)["targetPort"] = port
				deployment, service := render("deployment.yaml"), render("service.yaml")
				wantAddress := fmt.Sprintf("- name: PULSE_ADDR\n              value: \":%d\"", port)
				if !strings.Contains(deployment, wantAddress) {
					t.Errorf("persistence=%v targetPort=%d: cloud listener is not configured", enabled, port)
				}
				if !strings.Contains(deployment, fmt.Sprintf("containerPort: %d", port)) ||
					strings.Count(deployment, fmt.Sprintf("              port: %d\n", port)) != 2 ||
					!strings.Contains(service, fmt.Sprintf("targetPort: %d", port)) {
					t.Errorf("persistence=%v targetPort=%d: service/container/probe ports differ", enabled, port)
				}
			}
		})
	}
}
