package gomod

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

func TestParseOrigin(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		want    Origin
		wantErr error
	}{
		// The trap pair: these two differ only in whether "cli-tool" is the repo
		// or a subdirectory, which prefix matching cannot distinguish.
		{
			name: "separate repo, root module",
			path: "github.com/acme/cli-tool",
			want: Origin{Host: "github.com", Owner: "acme", Repo: "cli-tool"},
		},
		{
			name: "same-named module inside a monorepo",
			path: "github.com/acme/platform/cli-tool",
			want: Origin{Host: "github.com", Owner: "acme", Repo: "platform", Subdir: "cli-tool"},
		},

		{
			name: "single-element subdir",
			path: "github.com/acme/platform/service",
			want: Origin{Host: "github.com", Owner: "acme", Repo: "platform", Subdir: "service"},
		},
		{
			name: "multi-element subdir",
			path: "github.com/acme/platform/protocol/go",
			want: Origin{Host: "github.com", Owner: "acme", Repo: "platform", Subdir: "protocol/go"},
		},
		{
			name: "nested lib subdir",
			path: "github.com/acme/platform/lib/ocrypto",
			want: Origin{Host: "github.com", Owner: "acme", Repo: "platform", Subdir: "lib/ocrypto"},
		},

		// Major-version suffixes are part of the module path, never the repo
		// layout, so they must be stripped before the two-element rule runs.
		{
			name: "root module with major suffix",
			path: "github.com/beta-corp/app-server/v2",
			want: Origin{Host: "github.com", Owner: "beta-corp", Repo: "app-server", Major: "v2"},
		},
		{
			name: "subdir module with major suffix",
			path: "github.com/beta-corp/app-server/sdk/v2",
			want: Origin{Host: "github.com", Owner: "beta-corp", Repo: "app-server", Subdir: "sdk", Major: "v2"},
		},

		{
			name:    "owner only",
			path:    "github.com/acme",
			wantErr: ErrNotRepoPath,
		},
		{
			name:    "host only",
			path:    "github.com",
			wantErr: ErrNotRepoPath,
		},
		// Hosts we cannot map structurally must be rejected rather than guessed.
		{
			name:    "gopkg.in vanity path",
			path:    "gopkg.in/yaml.v3",
			wantErr: ErrNotRepoPath,
		},
		{
			name:    "golang.org/x",
			path:    "golang.org/x/mod",
			wantErr: ErrUnsupportedHost,
		},
		{
			name:    "gitlab nested subgroups are not mappable",
			path:    "gitlab.com/group/subgroup/project",
			wantErr: ErrUnsupportedHost,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseOrigin(tt.path)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestOriginSlug(t *testing.T) {
	o, err := ParseOrigin("github.com/acme/platform/service")
	require.NoError(t, err)
	assert.Equal(t, "acme/platform", o.Slug())
}

func TestTagFor(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		version string
		want    string
	}{
		{"root module", "github.com/acme/cli-tool", "v0.26.2", "v0.26.2"},
		{"single-element subdir", "github.com/acme/platform/service", "v0.11.6", "service/v0.11.6"},
		{"multi-element subdir", "github.com/acme/platform/protocol/go", "v0.13.0", "protocol/go/v0.13.0"},
		{"nested lib", "github.com/acme/platform/lib/ocrypto", "v0.7.0", "lib/ocrypto/v0.7.0"},
		// The major-version element lives in the module path only. Emitting
		// "sdk/v2/v2.7.1" here would resolve to nothing.
		{"subdir with major suffix", "github.com/beta-corp/app-server/sdk/v2", "v2.7.1", "sdk/v2.7.1"},
		{"root with major suffix", "github.com/beta-corp/app-server/v2", "v2.7.1", "v2.7.1"},
		// +incompatible is metadata about the module, not part of the version.
		// No git tag ever carries it, and an unresolvable tag is read further up
		// as a wrong module->repo mapping.
		{"incompatible root", "github.com/acme/cli-tool", "v2.0.0+incompatible", "v2.0.0"},
		{"incompatible subdir", "github.com/acme/platform/service", "v2.0.0+incompatible", "service/v2.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := ParseOrigin(tt.path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, o.TagFor(tt.version))
		})
	}
}

func TestPseudoCommit(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{
			name:    "pseudo-version on a tagged base",
			version: "v2.7.1-0.20260108153148-87305bdcc192",
			want:    "87305bdcc192",
		},
		{
			name:    "pseudo-version with no tagged base",
			version: "v0.0.0-20240227190045-46a1ea645a98",
			want:    "46a1ea645a98",
		},
		{"plain release", "v1.2.3", ""},
		{"incompatible release", "v28.5.2+incompatible", ""},
		{"prerelease that is not a pseudo-version", "v1.2.3-rc.1", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, PseudoCommit(tt.version))
		})
	}
}

func TestRevset(t *testing.T) {
	svc, err := ParseOrigin("github.com/acme/platform/service")
	require.NoError(t, err)

	// Tags resolve through present(tags(exact:…)) so that a same-named bookmark
	// cannot win, and a missing tag yields an empty set rather than an error.
	assert.Equal(t, `present(tags(exact:"service/v0.11.6"))`, svc.Revset("v0.11.6"))

	// Pseudo-versions carry their own commit, so no tag lookup is needed.
	dsp, err := ParseOrigin("github.com/beta-corp/app-server/sdk/v2")
	require.NoError(t, err)
	assert.Equal(t, "87305bdcc192", dsp.Revset("v2.7.1-0.20260108153148-87305bdcc192"))

	// A +incompatible version must resolve through the plain tag. Leaving the
	// suffix on yields a revset that matches nothing, which resolveAll reports
	// as an unfetched tag — a misdiagnosis the user cannot act on.
	assert.Equal(t, `present(tags(exact:"service/v2.0.0"))`, svc.Revset("v2.0.0+incompatible"))
}

func TestInOrg(t *testing.T) {
	prefixes := []string{"github.com/acme", "github.com/beta-corp/"}

	assert.True(t, InOrg("github.com/acme/platform/service", prefixes))
	assert.True(t, InOrg("github.com/acme/cli-tool", prefixes))
	assert.True(t, InOrg("github.com/beta-corp/app-server/v2", prefixes))
	// Exact match on the prefix itself.
	assert.True(t, InOrg("github.com/acme", prefixes))

	// Element-boundary matching: a longer owner name that merely starts with
	// the prefix must not match.
	assert.False(t, InOrg("github.com/acmex/thing", prefixes))
	assert.False(t, InOrg("github.com/acme-fork/platform", prefixes))
	assert.False(t, InOrg("github.com/spf13/cobra", prefixes))

	assert.False(t, InOrg("github.com/acme/platform", nil))
	assert.False(t, InOrg("github.com/acme/platform", []string{"", "  ", "/"}))
}

func TestMaxGoVersion(t *testing.T) {
	assert.Equal(t, "1.25.6", MaxGoVersion("1.24.0", "1.25.6", "1.21"))
	assert.Equal(t, "1.24.5", MaxGoVersion("1.24.5"))
	// A bare major.minor compares correctly against a full patch version.
	assert.Equal(t, "1.25", MaxGoVersion("1.24.9", "1.25"))
	assert.Equal(t, "1.24.1", MaxGoVersion("1.24", "1.24.1"))
	assert.Equal(t, "", MaxGoVersion())
	assert.Equal(t, "", MaxGoVersion("", "  "))
	assert.Equal(t, "1.22.0", MaxGoVersion("", "1.22.0"))

	// A `go` directive is not semver. Prereleases are legal in a real go.mod,
	// and semver.Compare rejects them, which would let "1.24" win and write a
	// go.work older than a member module requires.
	assert.Equal(t, "1.25rc1", MaxGoVersion("1.24", "1.25rc1"))
	assert.Equal(t, "1.25.0", MaxGoVersion("1.25rc1", "1.25.0"))

	// Unusable versions are dropped, not returned verbatim: emitting
	// `go <garbage>` into go.work fails far from the cause.
	assert.Equal(t, "1.24", MaxGoVersion("junk", "1.24"))
	assert.Equal(t, "", MaxGoVersion("junk", "also-junk"))
}

func TestLocalReplaceTargets(t *testing.T) {
	tests := []struct {
		name        string
		subdir      string
		gomod       string
		wantInRepo  []string
		wantEscaped []string
	}{
		{
			name:   "root module replacing a sibling subdir",
			subdir: "",
			gomod: `module github.com/beta-corp/app-server/v2
go 1.24.5
replace github.com/beta-corp/app-server/sdk/v2 => ./sdk
`,
			wantInRepo: []string{"sdk"},
		},
		{
			name:   "nested module replacing upward",
			subdir: "test/integration",
			gomod: `module github.com/acme/platform/test/integration
go 1.24.5
replace (
	github.com/acme/platform/lib/fixtures => ../../lib/fixtures
	github.com/acme/platform/lib/ocrypto => ../../lib/ocrypto
	github.com/acme/platform/protocol/go => ../../protocol/go
	github.com/acme/platform/sdk => ../../sdk
)
`,
			wantInRepo: []string{"lib/fixtures", "lib/ocrypto", "protocol/go", "sdk"},
		},
		{
			name:   "replacement with a version is not a local path",
			subdir: "",
			gomod: `module github.com/acme/app
go 1.24.5
replace github.com/docker/cli => github.com/docker/cli v28.5.2+incompatible
`,
		},
		{
			name:   "target escaping the repo root",
			subdir: "service",
			gomod: `module github.com/acme/app/service
go 1.24.5
replace github.com/other/thing => ../../../other-repo/thing
`,
			wantEscaped: []string{"../../../other-repo/thing"},
		},
		{
			name:   "absolute target",
			subdir: "",
			gomod: `module github.com/acme/app
go 1.24.5
replace github.com/other/thing => /opt/checkouts/thing
`,
			wantEscaped: []string{"/opt/checkouts/thing"},
		},
		{
			name:   "duplicate targets are collapsed",
			subdir: "",
			gomod: `module github.com/acme/app
go 1.24.5
replace (
	github.com/acme/app/a => ./shared
	github.com/acme/app/b => ./shared
)
`,
			wantInRepo: []string{"shared"},
		},
		{
			name:   "replacement pointing at the repo root itself",
			subdir: "sub",
			gomod: `module github.com/acme/app/sub
go 1.24.5
replace github.com/acme/app => ../
`,
			wantInRepo: []string{""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := modfile.Parse("go.mod", []byte(tt.gomod), nil)
			require.NoError(t, err)

			inRepo, escaped := LocalReplaceTargets(f, tt.subdir)
			assert.Equal(t, tt.wantInRepo, inRepo)
			assert.Equal(t, tt.wantEscaped, escaped)
		})
	}
}

func TestLocalReplaceTargetsNilFile(t *testing.T) {
	inRepo, escaped := LocalReplaceTargets(nil, "")
	assert.Nil(t, inRepo)
	assert.Nil(t, escaped)
}

func TestIsResolvableVersion(t *testing.T) {
	for _, v := range []string{
		"v1.2.3",
		"v2.7.1+incompatible",
		"v0.0.0-20260801120000-abcdefabcdef",
		"v1.0.0-rc.1",
	} {
		assert.True(t, IsResolvableVersion(v), "%q names a release", v)
	}
	for _, v := range []string{
		DevelVersion,
		"",
		"   ",
		"1.2.3", // no v prefix: not a Go module version
		"latest",
	} {
		assert.False(t, IsResolvableVersion(v), "%q names no release", v)
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v1.2.4", "v1.2.3", 1, true},
		{"v1.2.3", "v1.2.4", -1, true},
		{"v1.2.3", "v1.2.3", 0, true},
		// A pseudo-version sorts by its timestamp, below the release it
		// precedes and above the one it follows.
		{"v1.2.3-0.20260801120000-abcdefabcdef", "v1.2.3", -1, true},
		// "+incompatible" is metadata, not a difference in version.
		{"v2.0.0+incompatible", "v2.0.0", 0, true},
		{"  v1.2.3  ", "v1.2.3", 0, true},
	}
	for _, tt := range tests {
		got, ok := CompareVersions(tt.a, tt.b)
		assert.True(t, ok, "%q vs %q", tt.a, tt.b)
		assert.Equal(t, tt.want, got, "%q vs %q", tt.a, tt.b)
	}

	// Unorderable, and reported as such rather than ranked. semver.Compare puts
	// an invalid version below every valid one and calls two invalid ones
	// equal, which would report "(devel)" as a downgrade and two different
	// garbage strings as no drift at all.
	for _, tt := range [][2]string{
		{DevelVersion, "v1.2.3"},
		{"v1.2.3", DevelVersion},
		{DevelVersion, DevelVersion},
		{"", "v1.2.3"},
		{"1.2.3", "v1.2.3"},
	} {
		_, ok := CompareVersions(tt[0], tt[1])
		assert.False(t, ok, "%q vs %q is not an ordering", tt[0], tt[1])
	}
}

func TestToolchainVersion(t *testing.T) {
	assert.Equal(t, "1.27.0", ToolchainVersion("go1.27.0"))
	assert.Equal(t, "1.24", ToolchainVersion("go1.24"))
	assert.Equal(t, "1.25rc1", ToolchainVersion("go1.25rc1"))
	// A distributor's suffix is not part of a `go` directive.
	assert.Equal(t, "1.22.1", ToolchainVersion("go1.22.1-custom"))
	// Anything unrecognisable is dropped rather than written into go.work.
	assert.Empty(t, ToolchainVersion(""))
	assert.Empty(t, ToolchainVersion("devel"))
	assert.Empty(t, ToolchainVersion("gotip"))
}
