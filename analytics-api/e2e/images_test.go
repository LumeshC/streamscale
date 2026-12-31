package e2e_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
)

// imageOf describes one of our images. The names are fixed, so a run replaces the images of the last one;
// `make test-extraction-e2e` removes the replaced ones by this label.
func imageOf(t *testing.T, dockerfile, target string) testcontainers.FromDockerfile {
	var out bytes.Buffer
	t.Cleanup(func() { // the error of a failed build names the command, not its reason
		if s := out.String(); t.Failed() && s != "" && !strings.Contains(s, "Successfully built") {
			t.Logf("building %s:\n%s", dockerfile, s[max(0, len(s)-6000):])
		}
	})
	return testcontainers.FromDockerfile{Context: repoRoot(), Dockerfile: dockerfile, KeepImage: true, BuildLogWriter: &out,
		Repo: "streamscale-e2e", Tag: filepath.Base(filepath.Dir(dockerfile)),
		BuildOptionsModifier: func(o *client.ImageBuildOptions) {
			o.Target = target
			if o.Labels == nil {
				o.Labels = map[string]string{}
			}
			o.Labels["streamscale.e2e"] = "true"
		}}
}

const imagesLimit = 20 * time.Minute

// buildImages builds images under a limit of their own. Builds download packages: a slow server once took 12 of a
// test's 25 minutes, and a release failed in its last tests. Starting a container builds its image again, from the cache.
func buildImages(t *testing.T, images ...testcontainers.FromDockerfile) {
	t.Helper()
	requireDocker(t)
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	ctx, cancel := context.WithTimeout(context.Background(), imagesLimit)
	defer cancel()
	start := time.Now()
	for _, image := range images {
		if _, err := provider.BuildImage(ctx, &testcontainers.ContainerRequest{FromDockerfile: image}); err != nil {
			t.Fatalf("image %s after %s (limit for all: %s): %v", image.Tag, time.Since(start).Round(time.Second), imagesLimit, err)
		}
	}
	t.Logf("%d images built in %s", len(images), time.Since(start).Round(time.Second))
}

// extractionImages are those that setupExtraction and the tests on top of it start.
func extractionImages(t *testing.T) []testcontainers.FromDockerfile {
	return []testcontainers.FromDockerfile{
		imageOf(t, "analytics-api/e2e/testdata/fixture-server/Dockerfile", ""),
		imageOf(t, "egress-proxy/Dockerfile", ""),
		imageOf(t, "extraction-renderer/Dockerfile", "runtime"),
		imageOf(t, "extraction-worker/Dockerfile", "runtime"),
		imageOf(t, "intelligence-worker/Dockerfile", "runtime"),
		imageOf(t, "collector/Dockerfile", ""),
		imageOf(t, "stream-processor/Dockerfile", ""),
	}
}

func dashboardImage(t *testing.T, tag, dockerfile string) testcontainers.FromDockerfile {
	d := imageOf(t, "dashboard/Dockerfile", "")
	d.Context, d.Dockerfile, d.Tag = filepath.Join(repoRoot(), "dashboard"), dockerfile, tag
	return d
}
