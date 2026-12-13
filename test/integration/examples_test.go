package integration

import (
	"context"
	"maps"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/plan"
)

// example is what plan/build must do for one example: the registry login and
// one queue per source.
type example struct {
	login  string // the login step, arguments joined by spaces
	queues []queue
}

// queue is the expected queue of one source: its batches (tags per graph level,
// sorted) and its images by name.
type queue struct {
	id      string
	batches [][]string
	images  map[string]image
}

// image is what must be built for one image of an example.
type image struct {
	tag    string
	parent string            // the parent image ("" for a root)
	labels map[string]string // global + own labels; the automatic ones are checked too
	steps  []string          // each step's arguments joined by spaces, without the --label flags
}

// loginScript is the registry login every plan starts with (url "" is Docker
// Hub): the credentials from the environment, or the ones already configured
// without them.
func loginScript(executable, url string) string {
	if url != "" {
		url = " " + url
	}
	return `sh -c if [ -z "${REGISTRY_USERNAME:-}" ]; then echo "REGISTRY_USERNAME is not set: using the registry credentials already configured"; exit 0; fi; ` +
		`printf "%s" "$REGISTRY_PASSWORD" | ` + executable + ` login -u "$REGISTRY_USERNAME" --password-stdin` + url
}

// expectedPlans lists, for every example, exactly what plan/build must run.
var expectedPlans = map[string]example{
	"minimal": {
		login: loginScript("docker", ""),
		queues: []queue{
			{id: "main",
				batches: [][]string{{"acme/base:1.0.2"}, {"acme/base_app:1.0.2"}},
				images: map[string]image{
					"base": {tag: "acme/base:1.0.2", parent: "", labels: map[string]string{"layer": "base", "project": "minimal-example"},
						steps: []string{
							"docker buildx build -t acme/base:1.0.2 --load -f examples/minimal/src/Dockerfile.base --build-arg BASE=alpine:3.18 examples/minimal/src",
						}},
					"base_app": {tag: "acme/base_app:1.0.2", parent: "base", labels: map[string]string{"layer": "app", "project": "minimal-example"},
						steps: []string{
							"docker buildx build -t acme/base_app:1.0.2 --load -f examples/minimal/src/Dockerfile.app --build-arg BASE=acme/base:1.0.2 examples/minimal/src",
						}},
				},
			},
		},
	},
	"hierarchy": {
		login: loginScript("docker", ""),
		queues: []queue{
			{id: "main",
				batches: [][]string{{"acme/tools:1.0.1", "acme/ubuntu:22.04.2"}, {"acme/ubuntu_api:1.0.1", "acme/ubuntu_golang:1.23.7", "acme/ubuntu_nodejs22:22.0.1", "acme/ubuntu_nodejs:20.0.2"}, {"acme/ubuntu_golang_worker:1.0.2", "acme/ubuntu_nodejs_backend:1.0.2", "acme/ubuntu_nodejs_frontend:1.0.2"}},
				images: map[string]image{
					"ubuntu": {tag: "acme/ubuntu:22.04.2", parent: "", labels: map[string]string{"layer": "os", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu:22.04.2 --load -f examples/hierarchy/src/Dockerfile.ubuntu --build-arg BASE=ubuntu:22.04 examples/hierarchy/src",
						}},
					"tools": {tag: "acme/tools:1.0.1", parent: "", labels: map[string]string{"layer": "tools", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/tools:1.0.1 --load -f examples/hierarchy/src/Dockerfile.tools examples/hierarchy/src",
						}},
					"ubuntu_nodejs": {tag: "acme/ubuntu_nodejs:20.0.2", parent: "ubuntu", labels: map[string]string{"layer": "runtime", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_nodejs:20.0.2 --load -f examples/hierarchy/src/Dockerfile.nodejs --build-arg BASE=acme/ubuntu:22.04.2 --build-arg NODE_VERSION=20 examples/hierarchy/src",
						}},
					"ubuntu_nodejs22": {tag: "acme/ubuntu_nodejs22:22.0.1", parent: "ubuntu", labels: map[string]string{"layer": "runtime", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_nodejs22:22.0.1 --load -f examples/hierarchy/src/Dockerfile.nodejs --build-arg BASE=acme/ubuntu:22.04.2 --build-arg NODE_VERSION=22 examples/hierarchy/src",
						}},
					"ubuntu_golang": {tag: "acme/ubuntu_golang:1.23.7", parent: "ubuntu", labels: map[string]string{"layer": "runtime", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_golang:1.23.7 --load -f examples/hierarchy/src/Dockerfile.golang --build-arg BASE=acme/ubuntu:22.04.2 --build-arg GO_VERSION=1.23.5 examples/hierarchy/src",
						}},
					"ubuntu_api": {tag: "acme/ubuntu_api:1.0.1", parent: "ubuntu", labels: map[string]string{"layer": "app", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_api:1.0.1 --load -f examples/hierarchy/src/api/Dockerfile --build-arg BASE=acme/ubuntu:22.04.2 examples/hierarchy/src/api",
						}},
					"ubuntu_nodejs_frontend": {tag: "acme/ubuntu_nodejs_frontend:1.0.2", parent: "ubuntu_nodejs", labels: map[string]string{"layer": "app", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_nodejs_frontend:1.0.2 --load -f examples/hierarchy/src/frontend/Dockerfile --build-arg BASE=acme/ubuntu_nodejs:20.0.2 examples/hierarchy/src/frontend",
						}},
					"ubuntu_nodejs_backend": {tag: "acme/ubuntu_nodejs_backend:1.0.2", parent: "ubuntu_nodejs", labels: map[string]string{"layer": "app", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_nodejs_backend:1.0.2 --load -f examples/hierarchy/src/Dockerfile.backend --build-arg BASE=acme/ubuntu_nodejs:20.0.2 examples/hierarchy/src",
						}},
					"ubuntu_golang_worker": {tag: "acme/ubuntu_golang_worker:1.0.2", parent: "ubuntu_golang", labels: map[string]string{"layer": "app", "project": "hierarchy-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/ubuntu_golang_worker:1.0.2 --load -f examples/hierarchy/src/Dockerfile.worker --build-arg BASE=acme/ubuntu_golang:1.23.7 examples/hierarchy/src",
						}},
				},
			},
		},
	},
	"multiarch": {
		login: loginScript("docker", "registry.example.com"),
		queues: []queue{
			{id: "main",
				batches: [][]string{{"registry.example.com/myorg/ubuntu:22.04.2"}, {"registry.example.com/myorg/ubuntu_agent:1.0.1", "registry.example.com/myorg/ubuntu_golang:1.23.7"}, {"registry.example.com/myorg/ubuntu_agent_agent-app:1.0.1", "registry.example.com/myorg/ubuntu_golang_app:1.0.2"}},
				images: map[string]image{
					"ubuntu": {tag: "registry.example.com/myorg/ubuntu:22.04.2", parent: "", labels: map[string]string{"project": "multiarch-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64,linux/arm64 -t registry.example.com/myorg/ubuntu:22.04.2 --push --sbom=true -f examples/multiarch/src/Dockerfile.ubuntu --build-arg BASE=ubuntu:22.04 examples/multiarch/src",
						}},
					"ubuntu_golang": {tag: "registry.example.com/myorg/ubuntu_golang:1.23.7", parent: "ubuntu", labels: map[string]string{"project": "multiarch-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64,linux/arm64 -t registry.example.com/myorg/ubuntu_golang:1.23.7 --push --sbom=true -f examples/multiarch/src/Dockerfile.golang --build-arg BASE=registry.example.com/myorg/ubuntu:22.04.2 --build-arg GO_VERSION=1.23.5 examples/multiarch/src",
						}},
					"ubuntu_agent": {tag: "registry.example.com/myorg/ubuntu_agent:1.0.1", parent: "ubuntu", labels: map[string]string{"project": "multiarch-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t registry.example.com/myorg/ubuntu_agent:1.0.1 --push --sbom=true -f examples/multiarch/src/Dockerfile.agent --build-arg BASE=registry.example.com/myorg/ubuntu:22.04.2 examples/multiarch/src",
						}},
					"ubuntu_golang_app": {tag: "registry.example.com/myorg/ubuntu_golang_app:1.0.2", parent: "ubuntu_golang", labels: map[string]string{"project": "multiarch-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64,linux/arm64 -t registry.example.com/myorg/ubuntu_golang_app:1.0.2 --push --sbom=true -f examples/multiarch/src/Dockerfile.app --build-arg BASE=registry.example.com/myorg/ubuntu_golang:1.23.7 examples/multiarch/src",
						}},
					"ubuntu_agent_agent-app": {tag: "registry.example.com/myorg/ubuntu_agent_agent-app:1.0.1", parent: "ubuntu_agent", labels: map[string]string{"project": "multiarch-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t registry.example.com/myorg/ubuntu_agent_agent-app:1.0.1 --push --sbom=true -f examples/multiarch/src/Dockerfile.agent-app --build-arg BASE=registry.example.com/myorg/ubuntu_agent:1.0.1 examples/multiarch/src",
						}},
				},
			},
		},
	},
	"multisource": {
		login: loginScript("docker", ""),
		queues: []queue{
			{id: "main",
				batches: [][]string{{"acme/web-base:1.0.2"}, {"acme/web-base_admin:1.0.2", "acme/web-base_site:1.0.2"}},
				images: map[string]image{
					"web-base": {tag: "acme/web-base:1.0.2", parent: "", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/web-base:1.0.2 --load -f examples/multisource/src/Dockerfile.web-base --build-arg BASE=ubuntu:22.04 --build-arg NODE_VERSION=20 examples/multisource/src",
						}},
					"web-base_site": {tag: "acme/web-base_site:1.0.2", parent: "web-base", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/web-base_site:1.0.2 --load -f examples/multisource/src/Dockerfile.site --build-arg BASE=acme/web-base:1.0.2 examples/multisource/src",
						}},
					"web-base_admin": {tag: "acme/web-base_admin:1.0.2", parent: "web-base", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/web-base_admin:1.0.2 --load -f examples/multisource/src/Dockerfile.admin --build-arg BASE=acme/web-base:1.0.2 examples/multisource/src",
						}},
				},
			},
			{id: "services",
				batches: [][]string{{"acme/api-base:1.0.2"}, {"acme/api-base_api:1.0.2", "acme/api-base_worker:1.0.2"}},
				images: map[string]image{
					"api-base": {tag: "acme/api-base:1.0.2", parent: "", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/api-base:1.0.2 --load -f examples/multisource/src/Dockerfile.api-base --build-arg BASE=ubuntu:22.04 --build-arg GO_VERSION=1.23.5 examples/multisource/src",
						}},
					"api-base_api": {tag: "acme/api-base_api:1.0.2", parent: "api-base", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/api-base_api:1.0.2 --load -f examples/multisource/src/Dockerfile.api --build-arg BASE=acme/api-base:1.0.2 examples/multisource/src",
						}},
					"api-base_worker": {tag: "acme/api-base_worker:1.0.2", parent: "api-base", labels: map[string]string{"project": "multisource-example"},
						steps: []string{
							"docker buildx build --platform linux/amd64 -t acme/api-base_worker:1.0.2 --load -f examples/multisource/src/Dockerfile.worker --build-arg BASE=acme/api-base:1.0.2 examples/multisource/src",
						}},
				},
			},
		},
	},
	"podman": {
		login: loginScript("podman", "registry.example.com"),
		queues: []queue{
			{id: "main",
				batches: [][]string{{"registry.example.com/myorg/alpine:3.21.0"}, {"registry.example.com/myorg/alpine_python:3.13.0"}, {"registry.example.com/myorg/alpine_python_app:v1.1.0"}},
				images: map[string]image{
					"alpine": {tag: "registry.example.com/myorg/alpine:3.21.0", parent: "", labels: map[string]string{"project": "podman-example"},
						steps: []string{
							"podman manifest rm registry.example.com/myorg/alpine:3.21.0 || true",
							"podman build --platform linux/amd64,linux/arm64 --manifest registry.example.com/myorg/alpine:3.21.0 --jobs 2 -f examples/podman/src/Dockerfile.alpine --build-arg BASE=alpine:3.20 examples/podman/src",
							"podman manifest push --all registry.example.com/myorg/alpine:3.21.0 docker://registry.example.com/myorg/alpine:3.21.0",
						}},
					"alpine_python": {tag: "registry.example.com/myorg/alpine_python:3.13.0", parent: "alpine", labels: map[string]string{"project": "podman-example"},
						steps: []string{
							"podman manifest rm registry.example.com/myorg/alpine_python:3.13.0 || true",
							"podman build --platform linux/amd64,linux/arm64 --manifest registry.example.com/myorg/alpine_python:3.13.0 --jobs 2 -f examples/podman/src/Dockerfile.python --build-arg BASE=registry.example.com/myorg/alpine:3.21.0 examples/podman/src",
							"podman manifest push --all registry.example.com/myorg/alpine_python:3.13.0 docker://registry.example.com/myorg/alpine_python:3.13.0",
						}},
					"alpine_python_app": {tag: "registry.example.com/myorg/alpine_python_app:v1.1.0", parent: "alpine_python", labels: map[string]string{"project": "podman-example"},
						steps: []string{
							"podman manifest rm registry.example.com/myorg/alpine_python_app:v1.1.0 || true",
							"podman build --platform linux/amd64,linux/arm64 --manifest registry.example.com/myorg/alpine_python_app:v1.1.0 --jobs 2 -f examples/podman/src/app/Dockerfile --build-arg BASE=registry.example.com/myorg/alpine_python:3.13.0 examples/podman/src/app",
							"podman manifest push --all registry.example.com/myorg/alpine_python_app:v1.1.0 docker://registry.example.com/myorg/alpine_python_app:v1.1.0",
						}},
				},
			},
		},
	},
}

// TestExamplesPlan checks, for every example, that plan/build (plan.Resolve on
// the example loaded with its --sources) runs exactly the expected steps: the
// login, the queue per source, the batch order and, per image, its tag, labels
// and steps (Dockerfile, platforms, BASE and the other build args; --load or
// --push for docker; cleanup, build and manifest push for podman).
func TestExamplesPlan(t *testing.T) {
	for _, uc := range allExamples {
		t.Run(uc, func(t *testing.T) {
			want, ok := expectedPlans[uc]
			if !ok {
				t.Fatalf("no expected plan for example %q: add it to expectedPlans", uc)
			}
			_, p := resolve(t, uc, builder.ModeNormal)

			var login []string
			for _, l := range p.Login {
				login = append(login, strings.Join(l.Args, " "))
			}
			if strings.Join(login, "\n") != want.login {
				t.Errorf("login = %q, want %q", login, want.login)
			}

			if len(p.Queues) != len(want.queues) {
				t.Fatalf("queues = %d, want %d", len(p.Queues), len(want.queues))
			}
			for i, wq := range want.queues {
				q := p.Queues[i]
				if q.ID != wq.id {
					t.Errorf("queue %d = %q, want %q", i, q.ID, wq.id)
				}
				var batches [][]string
				for _, b := range q.Batches {
					tasks := slices.Clone(b.Tasks)
					sort.Strings(tasks)
					batches = append(batches, tasks)
				}
				if !slices.EqualFunc(batches, wq.batches, slices.Equal) {
					t.Errorf("queue %s batches = %v, want %v", q.ID, batches, wq.batches)
				}

				if len(q.Commands) != len(wq.images) {
					t.Errorf("queue %s: %d commands, want %d", q.ID, len(q.Commands), len(wq.images))
				}
				for _, c := range q.Commands {
					w, ok := wq.images[c.ImageName]
					if !ok {
						t.Errorf("queue %s: unexpected image %q", q.ID, c.ImageName)
						continue
					}
					checkImage(t, c, w, wq.images)
				}
			}
		})
	}
}

func checkImage(t *testing.T, c plan.BuildCommand, w image, images map[string]image) {
	t.Helper()
	if c.ImageTag != w.tag {
		t.Errorf("%s: tag = %q, want %q", c.ImageName, c.ImageTag, w.tag)
	}
	// A full plan holds every parent, so each child depends on its parent's
	// command, and the executor runs it only once the parent is built.
	if want := images[w.parent].tag; c.DependsOn != want {
		t.Errorf("%s: depends_on = %q, want %q (its parent)", c.ImageName, c.DependsOn, want)
	}

	// The standard OCI labels: name, version, and the image it is built FROM
	// (the BASE its steps pass: the parent's tag, or a root's base_image).
	labels := maps.Clone(w.labels)
	labels[plan.TitleLabel] = c.ImageName
	labels[plan.VersionLabel] = w.tag[strings.LastIndex(w.tag, ":")+1:]
	if base := c.BuildArgs["BASE"]; base != "" {
		labels[plan.BaseNameLabel] = base
	}
	// The examples are planned inside this repository: the revision label is
	// its checked-out commit (-dirty with uncommitted changes).
	labels[plan.RevisionLabel] = revision(t)
	got := maps.Clone(c.Labels)
	if !maps.Equal(got, labels) {
		t.Errorf("%s: labels = %v, want %v", c.ImageName, got, labels)
	}

	var steps []string
	for _, step := range c.Steps {
		line := strings.Join(withoutLabels(step.Args), " ")
		if step.IgnoreError {
			line += " || true"
		}
		steps = append(steps, line)
	}
	if !slices.Equal(steps, w.steps) {
		t.Errorf("%s: steps =\n  %s\nwant\n  %s", c.ImageName, strings.Join(steps, "\n  "), strings.Join(w.steps, "\n  "))
	}
	// Every label is passed to the build step.
	for k, v := range c.Labels {
		if !slices.ContainsFunc(c.Steps, func(step builder.Step) bool { return slices.Contains(step.Args, k+"="+v) }) {
			t.Errorf("%s: build step misses --label %s=%s", c.ImageName, k, v)
		}
	}
}

// revision returns the commit checked out in the working directory, with
// "-dirty" when a tracked file has uncommitted changes (untracked files don't
// count), as arbor labels it.
func revision(t *testing.T) string {
	t.Helper()
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	status, err := exec.Command("git", "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if len(status) > 0 {
		return strings.TrimSpace(string(head)) + "-dirty"
	}
	return strings.TrimSpace(string(head))
}

// withoutLabels drops the --label flags (checked through the labels) from a step.
func withoutLabels(step []string) []string {
	var out []string
	for i := 0; i < len(step); i++ {
		if step[i] == "--label" {
			i++
			continue
		}
		out = append(out, step[i])
	}
	return out
}

// TestExamplesPipeline runs each example end to end, like `build --dry-run`:
// plan, then execute it with the mock builder, which runs every step.
func TestExamplesPipeline(t *testing.T) {
	for _, uc := range allExamples {
		t.Run(uc, func(t *testing.T) {
			_, p := resolve(t, uc, builder.ModeMock)

			results, err := plan.NewExecutor(4, 30*time.Second).Execute(context.Background(), p)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			if len(results) != p.GetTotalCommands() {
				t.Errorf("expected %d results, got %d", p.GetTotalCommands(), len(results))
			}
			for _, r := range results {
				if r.Error != nil {
					t.Errorf("unexpected failure for %s: %v", r.Command.ImageTag, r.Error)
				}
			}
		})
	}
}
