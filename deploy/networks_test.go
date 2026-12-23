package deploy_test

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// Docker has room for about thirty networks whose addresses it chooses by itself. A machine with many projects runs out
// of them, so every network here has to bring its own, and different ones: all of these can run beside each other.
func TestEveryNetworkBringsItsAddresses(t *testing.T) {
	example, err := os.ReadFile("../.env.example")
	require.NoError(t, err)
	subnet := regexp.MustCompile(`(?m)^SUBNET=(.+)$`).FindStringSubmatch(string(example))
	require.NotNil(t, subnet)
	centre, err := os.ReadFile("centre.sh")
	require.NoError(t, err)
	pattern := strings.ReplaceAll(subnet[1], ".", `\.`)
	other := regexp.MustCompile(`s/\^SUBNET=` + regexp.QuoteMeta(pattern) + `\$/SUBNET=([\d.]+)/`).FindSubmatch(centre)
	require.NotNil(t, other, "centre.sh replaces the SUBNET of .env.example by another one")

	taken := map[string]netip.Prefix{}
	for _, file := range []struct{ name, subnet string }{
		{"../compose.yaml", subnet[1]}, {"../compose.yaml", string(other[1])},
		{"support-view/compose.yaml", ""}, {"../test/compose.yaml", ""},
	} {
		data, err := os.ReadFile(file.name)
		require.NoError(t, err)
		text := strings.ReplaceAll(string(data), "${SUBNET:?run make secrets}", file.subnet)
		var compose struct {
			Services map[string]struct {
				Networks    yaml.Node
				NetworkMode string `yaml:"network_mode"`
			}
			Networks map[string]struct {
				IPAM struct{ Config []struct{ Subnet string } }
			}
		}
		require.NoError(t, yaml.Unmarshal([]byte(text), &compose), file.name)
		require.NotEmpty(t, compose.Networks, "%s has the network that Docker makes when there is no other", file.name)
		for name, network := range compose.Networks {
			require.Len(t, network.IPAM.Config, 1, "the network %s in %s takes one from Docker", name, file.name)
			addresses, err := netip.ParsePrefix(network.IPAM.Config[0].Subnet)
			require.NoError(t, err, "%s in %s", name, file.name)
			for known, used := range taken {
				assert.False(t, addresses.Overlaps(used), "%s in %s and %s have the same addresses", name, file.name, known)
			}
			taken[name+" in "+file.name+" with "+file.subnet] = addresses
		}
		if _, ok := compose.Networks["default"]; ok {
			continue
		}
		for name, service := range compose.Services {
			assert.False(t, service.Networks.IsZero() && service.NetworkMode == "", "Docker makes a network for %s in %s", name, file.name)
		}
	}
	assert.Len(t, taken, 10)
}

func TestNetworksWithOtherAddresses(t *testing.T) {
	i := install(t)
	script, err := os.ReadFile("networks.sh")
	require.NoError(t, err)
	i.write("deploy/networks.sh", string(script))
	i.write(".env", "SUBNET=198.18.71\n")
	check := func() (string, error) {
		cmd := exec.Command("sh", filepath.Join(i.folder, "deploy/networks.sh"))
		cmd.Env = append(os.Environ(), "PATH="+filepath.Join(i.folder, "bin")+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := check()
	require.NoError(t, err, "there are no networks yet: %s", out)

	i.program("docker", `case "$*" in *_backend) echo 198.18.71.0/26 ;; *_edge) echo 198.18.71.64/26 ;; *) exit 1 ;; esac`)
	out, err = check()
	require.NoError(t, err, "they are as they should be: %s", out)

	i.program("docker", `case "$*" in *_backend) echo 198.18.71.0/26 ;; *_edge) echo 172.31.0.0/16 ;; *) exit 1 ;; esac`)
	out, err = check()
	require.Error(t, err)
	assert.Contains(t, out, "edge")
	assert.Contains(t, out, "172.31.0.0/16")
}
