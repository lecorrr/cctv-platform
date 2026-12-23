package web_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/web"
)

func get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	web.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func TestThePageLoadsOnlyItself(t *testing.T) {
	page := get("/")
	require.Equal(t, http.StatusOK, page.Code)
	policy := page.Header().Get("Content-Security-Policy")
	assert.Contains(t, policy, "default-src 'none'")
	assert.NotContains(t, policy, "unsafe")

	// Every address in the page and in its style is of a file that is here. A site has no internet to load others from.
	addresses := regexp.MustCompile(`(?:src|href)="([^"]+)"|url\("([^"]+)"\)`)
	for _, path := range []string{"/", "/style.css"} {
		found := addresses.FindAllStringSubmatch(get(path).Body.String(), -1)
		require.NotEmpty(t, found, path)
		for _, m := range found {
			assert.Equal(t, http.StatusOK, get(m[1]+m[2]).Code, "%s names %s", path, m[1]+m[2])
		}
	}
}

func TestThePageIsCompiled(t *testing.T) {
	sources, err := fs.Glob(os.DirFS("src"), "*.ts")
	require.NoError(t, err)
	require.NotEmpty(t, sources)
	for _, name := range sources {
		if strings.HasSuffix(name, ".d.ts") {
			continue // types and nothing else
		}
		script := get("/js/" + strings.TrimSuffix(name, ".ts") + ".js")
		assert.Equal(t, http.StatusOK, script.Code, `%s was not compiled, see "make page"`, name)
		assert.Contains(t, script.Header().Get("Content-Type"), "javascript")
	}
	assert.Equal(t, http.StatusNotFound, get("/js/").Code, "a list of files")
	assert.Equal(t, http.StatusNotFound, get("/etc/passwd").Code)
}
