// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// Each way to name a dependency that docker, compose, GitHub or pip accepts
// is recorded, or is a warning with its line. warn lists those lines.
func TestEveryShapeIsReadOrWarnedOf(t *testing.T) {
	const wf = ".github/workflows/a.yml"
	for _, tt := range []struct {
		name, path, in string
		want           []string
		warn           []int
	}{
		{"mount from an image", "Dockerfile", "FROM a:1 AS b\nRUN --network=none --mount=type=cache,target=/c --mount=type=bind,from=tool:2,target=/t \\\n  make\n",
			[]string{"Container_a@1:1", "Container_tool@2:2"}, nil},
		{"mount from a stage", "Dockerfile", "FROM a:1 AS b\nRUN --mount=from=b,target=/t make\nRUN --mount=from=0,target=/t make\n", []string{"Container_a@1:1"}, nil},
		{"mount, quoted, with a variable", "Dockerfile", "ARG T=tool:2\nRUN --mount=type=bind,\"from=$T\" make\n", []string{"Container_tool@2:2"}, nil},
		{"mount that cannot be read", "Dockerfile", "RUN --mount=type=bind,from=$T make\nRUN --mount=from= make\nRUN --mount type=bind,from=x make\n", nil, []int{1, 2, 3}},
		{"mount in a command is no flag", "Dockerfile", "RUN docker run --mount=from=x y\n", nil, nil},
		{"onbuild", "Dockerfile", "ONBUILD COPY --from=a:1 /x /x\nONBUILD RUN --mount=from=b:2 make\n", []string{"Container_a@1:1", "Container_b@2:2"}, nil},
		{"copy --from without a value", "Dockerfile", "COPY --from a:1 /x /x\n", nil, []int{1}},
		{"a comment between continued lines", "Dockerfile", "RUN \\\n# why\n\n  --mount=from=a:1 \\\n  make\n", []string{"Container_a@1:1"}, nil},
		{"syntax", "Dockerfile", "# syntax=docker/dockerfile:1.7\nFROM scratch\n# syntax=no/directive:1\n", []string{"Container_docker-dockerfile@1.7:1"}, nil},
		{"escape", "Dockerfile", "# escape=`\nFROM a:1\n", []string{"Container_a@1:2"}, []int{1}},
		{"escape as usual", "Dockerfile", "# escape=\\\nFROM a:1\n", []string{"Container_a@1:2"}, nil},

		{"compose, quoted keys", "compose.yml", "\"services\":\n  a:\n    \"image\": redis:7\n  b:\n    'image' : b:1 # why\n", []string{"Container_b@1:5", "Container_redis@7:3"}, nil},
		{"compose, flow", "compose.yml", "services: {a: {image: 'redis:7'}, b: {\"image\":\"b:1\"}}\n", []string{"Container_b@1:1", "Container_redis@7:1"}, nil},
		{"compose, value on the next line", "compose.yml", "services:\n  a:\n    image:\n      redis:7\n", []string{"Container_redis@7:4"}, nil},
		{"compose, alias", "compose.yml", "x-i: &i redis:7\nx-s: &s\n  image: b:1\nservices:\n  a: {image: *i}\n  c: {<<: *s}\n  d: *s\n", []string{"Container_b@1:3", "Container_redis@7:5"}, nil},
		{"compose, second document", "compose.yml", "services: {}\n---\nservices: {a: {image: b:1}}\n", []string{"Container_b@1:3"}, nil},
		{"compose, a default", "compose.yml", "services: {a: {image: \"${I:-redis:7}\"}}\n", []string{"Container_redis@7:1"}, nil},
		{"compose, no value and no default", "compose.yml", "services:\n  a: {image: \"${I:?set it}\"}\n", nil, []int{2}},
		{"compose, taken away", "compose.override.yaml", "services: {a: {image: !reset null}, b: {image: }, c: }\n", nil, nil},
		{"compose, text is no key", "compose.yml", "services:\n  a:\n    command: |\n      image: not/one:1\n", nil, nil},
		{"compose, image volume", "compose.yml", "services:\n  a:\n    volumes:\n      - ./x:/x\n      - type: image\n        source: data:1\n      - {type: bind, source: /y}\n", []string{"Container_data@1:6"}, nil},
		{"compose, build contexts", "compose.yml", "services:\n  a:\n    build:\n      context: .\n      additional_contexts:\n        x: docker-image://c:1\n        y: ../own\n        z: service:b\n  b:\n    build:\n      additional_contexts:\n        - x=docker-image://d:1\n",
			[]string{"Container_c@1:6", "Container_d@1:12"}, nil},
		{"compose, builds from elsewhere", "compose.yml", "services:\n  a:\n    build: https://example.invalid/x.git\n  b:\n    build:\n      context: git@example.invalid:x\n  c:\n    build:\n      dockerfile_inline: |\n        FROM a:1\n  d: {build: ./own}\n", nil, []int{3, 6, 9}},
		{"compose, merged", "compose.yml", "x-b: &b {build: \"https://example.invalid/x.git\"}\nx-v: &v\n  volumes: [{type: image, source: \"d:1\"}]\nservices:\n  a: {<<: [*b, *v]}\n", []string{"Container_d@1:3"}, []int{1}},
		{"compose, other files", "compose.yml", "include:\n  - infra.yml\n  - path: [sub/compose.yml, more.yml]\nservices:\n  a: {extends: {file: base.yml, service: x}}\n  b: {extends: a}\n", nil, []int{2, 3, 5}},
		{"compose, wrong shapes", "compose.yml", "services:\n  a:\n    image: [b:1]\n  b: c:1\n", nil, []int{3, 4}},
		{"compose, services as a list", "compose.yml", "services:\n  - web\n", nil, []int{2}},
		{"compose, no YAML", "compose.yml", "services:\n  a: {image: b:1}\n  c: \"x\\q\"\n", nil, []int{3}},

		{"job container", wf, "jobs:\n  j:\n    container: node:20\n    services:\n      db:\n        image: postgres:18\n      q: {\"image\": \"redis:7\"}\n", []string{"Container_node@20:3", "Container_postgres@18:6", "Container_redis@7:7"}, nil},
		{"job container, long form", wf, "jobs:\n  j:\n    container:\n      image: docker://ghcr.io/x/y:1\n      env: {A: b}\n", []string{"Container_ghcr.io-x-y@1:4"}, nil},
		{"job container that varies", wf, "jobs:\n  j:\n    container: ${{ matrix.image }}\n    services:\n      a: {image: \"${{ matrix.db }}\"}\n  k:\n    container: node:${{ matrix.v }}\n", []string{"Container_node@${{ matrix.v }}:7"}, []int{3, 5}},
		{"job container without an image", wf, "jobs:\n  j:\n    container: {options: --init}\n    services: [a]\n  k: {container: }\n", nil, []int{3, 4}},
		{"container as a name elsewhere", wf, "env:\n  container: not/one:1\njobs:\n  container:\n    steps:\n      - run: 'container: not/one:1'\n", nil, nil},
		{"uses, quoted key and flow", wf, "jobs:\n  j:\n    steps:\n      - \"uses\": a/b@v1\n      - {name: x, uses: 'c/d@v2'}\n", []string{"GitHub_a-b@v1:4", "GitHub_c-d@v2:5"}, nil},
		{"uses that is no text", wf, "jobs:\n  j:\n    steps:\n      - uses: [a/b@v1]\n", nil, []int{4}},
		{"uses in a script", wf, "jobs:\n  j:\n    steps:\n      - run: |\n          uses: not/one@v1\n", nil, nil},

		{"other lists", "requirements.txt", "-r requirements-dev.txt\n-rother.txt\n--requirement=https://example.invalid/requirements.txt\n-c constraints.txt\n--index-url https://example.invalid\n-e .\n-e git+https://example.invalid/x\n", nil, []int{2, 3, 7}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := parse(tt.path, tt.in)
			if tt.want == nil {
				tt.want = []string{}
			}
			if got := summary(r); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			var at []int
			for _, w := range r.Warnings {
				if w.Path != tt.path {
					t.Errorf("a warning names %q", w.Path)
				}
				at = append(at, w.Line)
			}
			if !reflect.DeepEqual(at, tt.warn) {
				t.Errorf("warnings %+v, want them at lines %v", r.Warnings, tt.warn)
			}
		})
	}
}

func TestComposeFilesByName(t *testing.T) {
	for p, want := range map[string]fileKind{
		"compose.yml": kindCompose, "a/compose.lxd.yml": kindCompose, "docker-compose.prod.yaml": kindCompose,
		"compose.go": kindNone, "decompose.yml": kindNone, "compose.txt": kindNone, "compose/x.yml": kindNone,
	} {
		if got := classify(p); got != want {
			t.Errorf("%s: kind %d, want %d", p, got, want)
		}
	}
}

// This repository's own manifests are all read, to the last line.
func TestOwnTreeIsReadWhole(t *testing.T) {
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Scan(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range r.Warnings {
		t.Errorf("%s:%s: %s", w.Path, strconv.Itoa(w.Line), w.Msg)
	}
	if len(r.Files) < 50 || len(r.Components) < 100 {
		t.Errorf("%d manifests, %d components: this is not the repository", len(r.Files), len(r.Components))
	}
}
