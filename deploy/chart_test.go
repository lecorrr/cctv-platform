package deploy_test

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// The chart and compose.yaml say the same twice, in two languages. These tests notice when only one of them was changed.

type variable struct {
	Name, Value string
	ValueFrom   struct {
		SecretKeyRef struct{ Name, Key string } `yaml:"secretKeyRef"`
	} `yaml:"valueFrom"`
}

type container struct {
	Name, Image     string
	Env             []variable
	ReadinessProbe  map[string]any `yaml:"readinessProbe"`
	SecurityContext struct {
		AllowPrivilegeEscalation *bool `yaml:"allowPrivilegeEscalation"`
		ReadOnlyRootFilesystem   bool  `yaml:"readOnlyRootFilesystem"`
		Capabilities             struct{ Drop []string }
	} `yaml:"securityContext"`
	Resources struct{ Requests, Limits map[string]string }
}

type resource struct {
	Kind     string
	Metadata struct {
		Name   string
		Labels map[string]string
	}
	Spec struct {
		PodSelector struct {
			MatchLabels map[string]string `yaml:"matchLabels"`
		} `yaml:"podSelector"`
		Egress []struct {
			To []struct {
				IPBlock struct {
					CIDR   string
					Except []string
				} `yaml:"ipBlock"`
			}
		}
		VolumeName string                      `yaml:"volumeName"`
		HostPath   struct{ Path, Type string } `yaml:"hostPath"`
		Template   struct {
			Metadata struct{ Labels, Annotations map[string]string }
			Spec     struct {
				AutomountServiceAccountToken *bool `yaml:"automountServiceAccountToken"`
				EnableServiceLinks           *bool `yaml:"enableServiceLinks"`
				SecurityContext              struct {
					RunAsNonRoot bool `yaml:"runAsNonRoot"`
					RunAsUser    int  `yaml:"runAsUser"`
				} `yaml:"securityContext"`
				Containers []container
				Volumes    []struct {
					Name                  string
					PersistentVolumeClaim struct {
						ClaimName string `yaml:"claimName"`
					} `yaml:"persistentVolumeClaim"`
				}
			}
		}
	}
}

func (r resource) hasPods() bool { return len(r.Spec.Template.Spec.Containers) > 0 }

// chart returns what Helm makes of the chart, with more values than the usual ones if there are any.
func chart(t *testing.T, values ...string) []resource {
	t.Helper()
	helm := strings.Fields(os.Getenv("HELM"))
	if len(helm) == 0 {
		t.Skip("HELM is not set, see make test-chart")
	}
	values = append(values, "demo.enabled=true", "host=cctv.test", "centre.open=true")
	cmd := exec.Command(helm[0], append(helm[1:], "template", "cctv", "chart", "--set", strings.Join(values, ","))...)
	var out, problems bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problems
	require.NoError(t, cmd.Run(), "%s", &problems)
	var found []resource
	for documents := yaml.NewDecoder(&out); ; {
		var r resource
		err := documents.Decode(&r)
		if errors.Is(err, io.EOF) {
			return found
		}
		require.NoError(t, err)
		if r.Kind != "" {
			found = append(found, r)
		}
	}
}

type composeService struct {
	Image       string
	Environment map[string]string
	MemLimit    string `yaml:"mem_limit"`
}

func composeFile(t *testing.T) map[string]composeService {
	t.Helper()
	data, err := os.ReadFile("../compose.yaml")
	require.NoError(t, err)
	var file struct{ Services map[string]composeService }
	require.NoError(t, yaml.Unmarshal(data, &file))
	return file.Services
}

var interpolated = regexp.MustCompile(`^\$\{([A-Z_]+)`)

// inPod is what compose.yaml sets, in the way the chart does: a password is KEY(NAME), and one inside of an address is a
// variable of its own.
func inPod(environment map[string]string) map[string]string {
	variables := map[string]string{}
	for name, value := range environment {
		if role, rest, ok := strings.Cut(strings.TrimPrefix(value, "postgres://"), ":${"); ok && name == "DATABASE_URL" {
			key, address, _ := strings.Cut(rest, "}")
			key, _, _ = strings.Cut(key, ":")
			variables["DATABASE_PASSWORD"] = "KEY(" + key + ")"
			value = "postgres://" + role + ":$(DATABASE_PASSWORD)" + address
		} else if m := interpolated.FindStringSubmatch(value); m != nil {
			value = "KEY(" + m[1] + ")"
		}
		variables[name] = value
	}
	return variables
}

// These come from values.yaml, or have a reason to differ.
var adjustable = []string{"DETECTIONS_MAX_BYTES", "RECORDINGS_MAX_AGE", "MTX_PATHDEFAULTS_RECORDDELETEAFTER", "TRUSTED_PROXIES", "TZ", "CAMERAS", "RATE"}

func TestTheChartSaysWhatComposeSays(t *testing.T) {
	resources, services := chart(t), composeFile(t)
	// Names that differ, and what the chart needs for its own reasons.
	composeNames := map[string]string{"toolbox/ctl": "ctl"}
	extra := map[string][]string{"qdrant": {"QDRANT_INIT_FILE_PATH"}, "ctl": {"INGEST_DB_PASSWORD", "ALERTER_DB_PASSWORD",
		"RECORDER_DB_PASSWORD", "API_DB_PASSWORD", "CENTRE_DB_PASSWORD", "UPLINK_DB_PASSWORD"}}
	compared := map[string]bool{}
	for _, r := range resources {
		for _, c := range r.Spec.Template.Spec.Containers {
			name := c.Name
			if n, ok := composeNames[r.Metadata.Name+"/"+c.Name]; ok {
				name = n
			}
			service, ok := services[name]
			if !assert.True(t, ok, "compose.yaml has no %s", name) {
				continue
			}
			compared[name] = true
			image := strings.Replace(service.Image, "cctv-platform:${VERSION:?run make image}", "cctv-platform:v0.5.0", 1)
			assert.Equal(t, image, regexp.MustCompile(`(cctv-platform):.*`).ReplaceAllString(c.Image, "$1:v0.5.0"), name)

			has := map[string]string{}
			for _, v := range c.Env {
				if v.ValueFrom.SecretKeyRef.Key != "" {
					assert.Equal(t, "cctv-secrets", v.ValueFrom.SecretKeyRef.Name)
					v.Value = "KEY(" + v.ValueFrom.SecretKeyRef.Key + ")"
				}
				has[v.Name] = v.Value
			}
			want := inPod(service.Environment)
			for _, name := range slices.Concat(adjustable, extra[name]) {
				delete(has, name)
				delete(want, name)
			}
			assert.Equal(t, want, has, "the environment of %s", name)
			if service.MemLimit != "" {
				assert.Equal(t, strings.ToUpper(service.MemLimit)+"i", c.Resources.Limits["memory"], "the memory of %s", name)
			}
		}
	}
	for name := range services {
		if name != "opcli" { // it runs where the operator is
			assert.True(t, compared[name], "the chart has no %s", name)
		}
	}
}

func TestEverySecretIsMade(t *testing.T) {
	example, err := os.ReadFile("../.env.example")
	require.NoError(t, err)
	made := settings(t, string(example))
	for _, r := range chart(t) {
		for _, c := range r.Spec.Template.Spec.Containers {
			for _, v := range c.Env {
				if key := v.ValueFrom.SecretKeyRef.Key; key != "" && key != "DEMO_DEVICE_KEY" { // "make demo" makes that one
					assert.Contains(t, made, key, "%s uses it", c.Name)
				}
			}
		}
	}
}

func TestEveryPodIsLockedIn(t *testing.T) {
	resources := chart(t)
	guarded := map[string]bool{}
	for _, r := range resources {
		if r.Kind == "NetworkPolicy" {
			guarded[r.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"]] = true
		}
	}
	pods := 0
	for _, r := range resources {
		if !r.hasPods() {
			continue
		}
		pods++
		name, spec := r.Metadata.Name, r.Spec.Template.Spec
		assert.Equal(t, new(false), spec.AutomountServiceAccountToken, "%s must not talk to Kubernetes", name)
		assert.Equal(t, new(false), spec.EnableServiceLinks, "%s would get variables that nobody wrote", name)
		assert.True(t, spec.SecurityContext.RunAsNonRoot, name)
		assert.NotZero(t, spec.SecurityContext.RunAsUser, name)
		assert.True(t, guarded[r.Metadata.Labels["app.kubernetes.io/name"]], "no rule says who may talk to %s", name)
		for _, c := range spec.Containers {
			assert.Equal(t, new(false), c.SecurityContext.AllowPrivilegeEscalation, c.Name)
			assert.Equal(t, []string{"ALL"}, c.SecurityContext.Capabilities.Drop, c.Name)
			assert.Equal(t, c.Name != "clickhouse", c.SecurityContext.ReadOnlyRootFilesystem, c.Name)
			assert.NotEmpty(t, c.Resources.Limits["memory"], c.Name)
			assert.Subset(t, slices.Collect(maps.Keys(c.Resources.Requests)), []string{"cpu", "memory"}, c.Name)
			if r.Kind != "Job" && name != "toolbox" {
				assert.NotEmpty(t, c.ReadinessProbe, c.Name)
			}
		}
	}
	assert.Greater(t, pods, 15)
}

// Packets for a service whose pod is away have to be refused here. As a part of the world outside they would leave the
// server, and nobody would ever answer.
func TestTheWorldOutsideIsNotTheCluster(t *testing.T) {
	reach := 0
	for _, r := range chart(t) {
		for _, rule := range r.Spec.Egress {
			for _, to := range rule.To {
				if to.IPBlock.CIDR != "" {
					reach++
					assert.ElementsMatch(t, []string{"10.42.0.0/16", "10.43.0.0/16"}, to.IPBlock.Except, r.Metadata.Name)
				}
			}
		}
	}
	assert.Equal(t, 3, reach, "MediaMTX, the uplink and the toolbox")
}

// Kubernetes does not let anybody change the place of a volume, so every folder for the backups has a volume of its own.
func TestTheChartCanMoveTheBackups(t *testing.T) {
	seen := map[string]string{}
	for _, folder := range []string{"", "/mnt/backup", "/mnt/other"} {
		claims, folders := map[string]string{}, map[string]string{}
		var mounted string
		for _, r := range chart(t, "backupFolder="+folder) {
			switch r.Kind {
			case "PersistentVolumeClaim":
				claims[r.Metadata.Name] = r.Spec.VolumeName
			case "PersistentVolume":
				assert.Equal(t, "Directory", r.Spec.HostPath.Type, "a share that is not mounted must not become a folder")
				folders[r.Metadata.Name] = r.Spec.HostPath.Path
			}
			for _, v := range r.Spec.Template.Spec.Volumes {
				if claim := v.PersistentVolumeClaim.ClaimName; claim != "" {
					assert.Contains(t, claims, claim, "%s mounts it", r.Metadata.Name)
				}
				if v.Name == "backups" {
					mounted = v.PersistentVolumeClaim.ClaimName
				}
			}
		}
		require.Contains(t, claims, mounted)
		assert.Equal(t, folder, folders[claims[mounted]])
		assert.NotContains(t, seen, mounted, "%s and %s have the same volume", folder, seen[mounted])
		seen[mounted] = folder
	}
}

func TestTheChartLeavesDatabasesAloneInAnUpdate(t *testing.T) {
	databases := func(version string) map[string]string {
		found := map[string]string{}
		for _, r := range chart(t, "version="+version) {
			if r.Kind == "StatefulSet" {
				pod, err := yaml.Marshal(r.Spec.Template)
				require.NoError(t, err)
				found[r.Metadata.Name] = string(pod)
			}
		}
		return found
	}
	before, after := databases("v1.0.0"), databases("v1.0.1")
	require.Len(t, before, 5)
	for name, pod := range before {
		assert.Equal(t, pod, after[name], "%s would start again", name)
	}
}
