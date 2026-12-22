// Package deploy_test runs the scripts of this folder that can lose an installation.
package deploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// installation is a copy of the files that secrets.sh needs. Its docker knows no volumes.
type installation struct {
	t      *testing.T
	folder string
}

func install(t *testing.T) installation {
	t.Helper()
	i := installation{t, t.TempDir()}
	for _, name := range []string{"deploy/secrets.sh", ".env.example"} {
		data, err := os.ReadFile("../" + name)
		require.NoError(t, err)
		i.write(name, string(data))
	}
	i.program("docker", "exit 1")
	return i
}

func (i installation) write(name, text string) {
	i.t.Helper()
	path := filepath.Join(i.folder, name)
	require.NoError(i.t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(i.t, os.WriteFile(path, []byte(text), 0o600))
}

// program puts a program of its own before that of the system.
func (i installation) program(name, script string) {
	i.t.Helper()
	i.write("bin/"+name, "#!/bin/sh\n"+script+"\n")
	require.NoError(i.t, os.Chmod(filepath.Join(i.folder, "bin", name), 0o700))
}

func (i installation) run() (string, error) {
	i.t.Helper()
	cmd := exec.Command("sh", filepath.Join(i.folder, "deploy/secrets.sh"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(i.folder, "bin")+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	assert.NoFileExists(i.t, filepath.Join(i.folder, ".env.tmp"))
	return string(out), err
}

func (i installation) env() string {
	i.t.Helper()
	data, err := os.ReadFile(filepath.Join(i.folder, ".env"))
	require.NoError(i.t, err)
	return string(data)
}

var (
	setting = regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]*)=(.*)$`)
	secret  = regexp.MustCompile(`^s[0-9a-f]{40}$`)
)

func settings(t *testing.T, env string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, line := range setting.FindAllStringSubmatch(env, -1) {
		require.NotContains(t, found, line[1], "it is there twice")
		found[line[1]] = line[2]
	}
	return found
}

func TestANewInstallationGetsItsOwnPasswords(t *testing.T) {
	i := install(t)
	out, err := i.run()
	require.NoError(t, err, out)
	example, err := os.ReadFile("../.env.example")
	require.NoError(t, err)
	got, seen := settings(t, i.env()), map[string]string{}
	for name, value := range settings(t, string(example)) {
		if value != "" {
			assert.Equal(t, value, got[name])
			continue
		}
		assert.Regexp(t, secret, got[name], name)
		assert.NotContains(t, seen, got[name], "%s has the password of %s", name, seen[got[name]])
		seen[got[name]] = name
	}
	info, err := os.Stat(filepath.Join(i.folder, ".env"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	before := i.env()
	out, err = i.run()
	require.NoError(t, err, out)
	assert.Empty(t, out)
	assert.Equal(t, before, i.env(), "a second run changes nothing")
}

func TestAnUpdateKeepsThePasswords(t *testing.T) {
	i := install(t)
	// Of version 0.1, changed by hand, without the end of its last line.
	const old = "# mine\nPOSTGRES_PASSWORD=sold\nAPI_PORT=9080\nNATS_API_PASSWORD="
	i.write(".env", old)
	out, err := i.run()
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(i.env(), old+"\n"), i.env())
	got := settings(t, i.env())
	assert.Equal(t, "sold", got["POSTGRES_PASSWORD"])
	assert.Equal(t, "9080", got["API_PORT"])
	assert.Empty(t, got["NATS_API_PASSWORD"], "an empty line is somebody's own choice")
	assert.Regexp(t, secret, got["CAMERA_SECRET"])
	assert.Equal(t, "24h", got["RECORDINGS_MAX_AGE"])
	assert.Contains(t, out, "CAMERA_SECRET")
	assert.NotContains(t, out, got["CAMERA_SECRET"])
}

func TestNothingIsWrittenWithoutRandomness(t *testing.T) {
	for name, od := range map[string]string{"no od": "exit 1", "od says too little": "echo ' 01 02'"} {
		t.Run(name, func(t *testing.T) {
			i := install(t)
			i.program("od", od)
			_, err := i.run()
			require.Error(t, err)
			assert.NoFileExists(t, filepath.Join(i.folder, ".env"))
			i.write(".env", "POSTGRES_PASSWORD=sold\n")
			_, err = i.run()
			require.Error(t, err)
			assert.Equal(t, "POSTGRES_PASSWORD=sold\n", i.env())
		})
	}
}

func TestTheVolumesOfAnotherInstallationAreNotLockedOut(t *testing.T) {
	i := install(t)
	i.program("docker", "exit 0")
	out, err := i.run()
	require.Error(t, err)
	assert.Contains(t, out, "expect the passwords in its .env")
	assert.NoFileExists(t, filepath.Join(i.folder, ".env"))
}
