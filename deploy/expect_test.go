package deploy_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestADrillAcceptsNoLateAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		answer, prints string
		works          bool
	}{
		"in time":  {"echo 503", `^  it says so \.\.\. ok\n$`, true},
		"too late": {"sleep 3; echo 503", `FAILED after \d seconds\n503\n$`, false},
		"wrong":    {"echo 200", `FAILED after \d seconds\n200\n$`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			drill := exec.Command("sh", "-euc", `. ./expect.sh; ask() { `+c.answer+`; }; expect "it says so" 503 ask`)
			drill.Env = append(os.Environ(), "PATIENCE=1")
			printed, err := drill.CombinedOutput()
			assert.Regexp(t, c.prints, string(printed))
			assert.Equal(t, c.works, err == nil)
		})
	}
}
