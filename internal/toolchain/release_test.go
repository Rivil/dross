package toolchain

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var (
	sum256   = strings.Repeat("a1", 32)
	sum512   = strings.Repeat("b2", 64)
	linuxX64 = Platform{"Linux", "x86_64"}
)

// publisher serves pages by path over TLS. An unlisted path is a 404.
func publisher(t *testing.T, pages map[string]string) *Publishers {
	t.Helper()
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "$HOST", r.Host)))
	})
}

func serve(t *testing.T, h http.HandlerFunc) *Publishers {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	p := NewPublishers(Endpoints{Go: srv.URL + "/go", Node: srv.URL + "/node", Dotnet: srv.URL + "/dotnet"}, 5*time.Second)
	p.client.Transport = srv.Client().Transport
	return p
}

func lookup(t *testing.T, p *Publishers, pin Pin, host Platform) Release {
	t.Helper()
	r, err := p.Lookup(context.Background(), pin, host)
	if err != nil {
		t.Fatalf("Lookup(%s %s): %v", pin.Runtime, pin.Text, err)
	}
	return r
}

// lookupFails returns the error's text, having checked it holds every want.
func lookupFails(t *testing.T, p *Publishers, pin Pin, host Platform, wants ...string) string {
	t.Helper()
	r, err := p.Lookup(context.Background(), pin, host)
	if err == nil {
		t.Fatalf("Lookup(%s %s) = %+v, want an error", pin.Runtime, pin.Text, r)
	}
	if r != (Release{}) {
		t.Errorf("an error came with a release: %+v", r)
	}
	for _, w := range wants {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not say %q", err, w)
		}
	}
	return err.Error()
}

func goPin(t *testing.T, version string) Pin {
	return mustRead(t, Go, "", map[string]string{"go.mod": "module x\ngo " + version + "\n"})
}

func dotnetPin(t *testing.T, version string) Pin {
	return mustRead(t, Dotnet, "", map[string]string{"global.json": `{"sdk":{"version":"` + version + `"}}`})
}

func nodePin(t *testing.T, nvmrc, engine string) Pin {
	files := map[string]string{}
	if nvmrc != "" {
		files[".nvmrc"] = nvmrc
	}
	if engine != "" {
		files["package.json"] = engines(engine)
	}
	return mustRead(t, Node, "", files)
}

const nodeIndex = `[{"version":"v27.0.0-alpha.0"},{"version":"v25.0.0"},{"version":"v24.21.0"},{"version":"v24.9.3"},
	{"version":"v24.9.10"},{"version":"v22.23.1"},{"version":"v22.22.0"},{"version":"v22.21.0"}]`

func nodePages(versions ...string) map[string]string {
	pages := map[string]string{"/node/index.json": nodeIndex}
	for _, v := range versions {
		var b strings.Builder
		for _, on := range []string{"linux-x64-musl", "linux-x64", "linux-arm64", "darwin-arm64"} {
			fmt.Fprintf(&b, "%s  node-v%s-%s.tar.gz\n%s  node-v%s-%s.tar.xz\n", sum256, v, on, strings.Repeat("0", 64), v, on)
		}
		pages["/node/v"+v+"/SHASUMS256.txt"] = b.String()
	}
	return pages
}

func TestNodeRangePicksNewestOfLowestMajor(t *testing.T) {
	p := publisher(t, nodePages("22.23.1", "24.21.0", "24.9.10", "25.0.0"))
	for _, tc := range []struct{ nvmrc, engines, want string }{
		{"", ">=22.22.0", "22.23.1"},
		{"", ">=24 <25", "24.21.0"},
		{"", ">=22.99.0", "24.21.0"},
		{"24", "<24.10", "24.9.10"},
	} {
		r := lookup(t, p, nodePin(t, tc.nvmrc, tc.engines), linuxX64)
		file := "node-v" + tc.want + "-linux-x64.tar.gz"
		if r.Version != tc.want || r.File != file || r.URL != p.endpoints.Node+"/v"+tc.want+"/"+file ||
			r.Algo != "sha256" || r.Sum != sum256 || r.Runtime != Node {
			t.Errorf("nvmrc %q engines %q: %+v, want %s", tc.nvmrc, tc.engines, r, tc.want)
		}
	}
	lookupFails(t, p, nodePin(t, "", ">=26"), linuxX64, ">=26", "package.json")
}

func TestExactNodePinNeverReadsTheIndex(t *testing.T) {
	pages := nodePages("24.21.0")
	p := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "index.json") {
			t.Error("an exact pin read the release index")
		}
		_, _ = w.Write([]byte(pages[r.URL.Path]))
	})
	if r := lookup(t, p, nodePin(t, "v24.21.0", ""), linuxX64); r.Version != "24.21.0" {
		t.Errorf("release = %+v", r)
	}
}

func TestNodeChecksumMustBeListed(t *testing.T) {
	const file = "node-v24.21.0-linux-x64.tar.gz"
	for name, sums := range map[string]string{
		"file missing":    sum256 + "  node-v24.21.0-linux-x64-musl.tar.gz\n",
		"empty hash":      "  " + file + "\n",
		"wrong length":    strings.Repeat("a", 63) + "  " + file + "\n",
		"wrong algorithm": sum512 + "  " + file + "\n",
		"not hex":         strings.Repeat("z", 64) + "  " + file + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := publisher(t, map[string]string{"/node/v24.21.0/SHASUMS256.txt": sums})
			lookupFails(t, p, nodePin(t, "24.21.0", ""), linuxX64, file)
		})
	}
}

func goEntry(version, sum string) string {
	file := func(os, arch, ext, kind, sum string) string {
		return fmt.Sprintf(`{"filename":"%s.%s-%s.%s","os":"%s","arch":"%s","kind":"%s","sha256":"%s"}`, version, os, arch, ext, os, arch, kind, sum)
	}
	other := strings.Repeat("0", 64)
	return fmt.Sprintf(`{"version":"%s","files":[{"filename":"%s.src.tar.gz","os":"","arch":"","kind":"source","sha256":"%s"},%s,%s,%s,%s]}`,
		version, version, other,
		file("darwin", "arm64", "pkg", "installer", other), file("darwin", "arm64", "tar.gz", "archive", sum),
		file("linux", "amd64", "tar.gz", "archive", sum), file("linux", "arm64", "tar.gz", "archive", sum))
}

func goPages(entries ...string) map[string]string {
	return map[string]string{"/go/": "[" + strings.Join(entries, ",") + "]"}
}

func TestGoRelease(t *testing.T) {
	var asked string
	list := goPages(goEntry("go1.25.0", sum256), goEntry("go1.24.9", sum256), goEntry("go1.24.10", sum256),
		goEntry("go1.24rc1", sum256), goEntry("go1.24.0", sum256))["/go/"]
	p := serve(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.RawQuery
		_, _ = w.Write([]byte(list))
	})
	r := lookup(t, p, goPin(t, "1.24"), linuxX64)
	want := Release{Go, "1.24.10", "go1.24.10.linux-amd64.tar.gz", p.endpoints.Go + "/go1.24.10.linux-amd64.tar.gz", "sha256", sum256}
	if r != want {
		t.Errorf("go 1.24 = %+v, want %+v", r, want)
	}
	if asked != "mode=json&include=all" {
		t.Errorf("asked for %q: without include=all go.dev leaves old releases out", asked)
	}
	if r := lookup(t, p, goPin(t, "1.24.0"), linuxX64); r.Version != "1.24.0" {
		t.Errorf("go 1.24.0 = %+v", r)
	}
	if got := lookupFails(t, p, goPin(t, "1.24.11"), linuxX64, "1.24.11", "go.mod"); strings.Contains(got, "1.24.10") {
		t.Errorf("an unlisted version offers another: %s", got)
	}
}

func dotnetPages() map[string]string {
	file := func(kind, ext, sum string) string {
		return fmt.Sprintf(`{"name":"dotnet-%s-linux-x64.%s","rid":"linux-x64","url":"https://$HOST/%s/dotnet-%s-9.0.100-linux-x64.%s","hash":"%s"}`, kind, ext, kind, kind, ext, sum)
	}
	other := strings.Repeat("0", 128)
	sdk := `"version":"9.0.100","files":[` + file("sdk", "zip", other) + "," + file("sdk", "tar.gz", strings.ToUpper(sum512)) + `]`
	return map[string]string{
		"/dotnet/9.0/releases.json": `{"releases":[
			{"runtime":{"version":"9.0.100","files":[` + file("runtime", "tar.gz", other) + `]},
			 "sdk":{"version":"9.0.200","files":null},"sdks":[{"version":"9.0.200","files":[]},{` + sdk + `}]}]}`,
		"/dotnet/2.1/releases.json": `{"releases":[{"sdk":{` + strings.ReplaceAll(sdk, "9.0.100", "2.1.300") + `},"sdks":null}]}`,
	}
}

func TestDotnetRelease(t *testing.T) {
	p := publisher(t, dotnetPages())
	r := lookup(t, p, dotnetPin(t, "9.0.100"), linuxX64)
	const file = "dotnet-sdk-9.0.100-linux-x64.tar.gz"
	if r.Version != "9.0.100" || r.File != file || !strings.HasSuffix(r.URL, "/sdk/"+file) || r.Algo != "sha512" || r.Sum != sum512 {
		t.Errorf("release = %+v, want the SDK's tar.gz with its sha512", r)
	}
	if r := lookup(t, p, dotnetPin(t, "2.1.300"), linuxX64); r.Version != "2.1.300" {
		t.Errorf("an SDK listed only under sdk = %+v", r)
	}
	if got := lookupFails(t, p, dotnetPin(t, "9.0.101"), linuxX64, "9.0.101", "global.json"); strings.Contains(got, "9.0.100") {
		t.Errorf("an unlisted version offers another: %s", got)
	}
	lookupFails(t, p, dotnetPin(t, "8.0.100"), linuxX64, "8.0.100", "global.json", errUnlisted.Error())
	lookupFails(t, p, dotnetPin(t, "9.0.200"), linuxX64, "9.0.200", "linux-x64")
}

func TestPlatformNames(t *testing.T) {
	pages := nodePages("24.21.0")
	pages["/go/"] = goPages(goEntry("go1.27.5", sum256))["/go/"]
	pages["/dotnet/9.0/releases.json"] = `{"releases":[{"sdks":[{"version":"9.0.100","files":[` +
		strings.Join([]string{dotnetRID("linux-x64"), dotnetRID("linux-arm64"), dotnetRID("osx-arm64")}, ",") + `]}]}]}`
	p := publisher(t, pages)
	pins := []Pin{goPin(t, "1.27.5"), nodePin(t, "24.21.0", ""), dotnetPin(t, "9.0.100")}
	for host, want := range map[Platform][]string{
		linuxX64:             {"linux-amd64", "linux-x64", "linux-x64"},
		{"Linux", "aarch64"}: {"linux-arm64", "linux-arm64", "linux-arm64"},
		{"Darwin", "arm64"}:  {"darwin-arm64", "darwin-arm64", "osx-arm64"},
	} {
		for i, pin := range pins {
			if r := lookup(t, p, pin, host); !strings.HasSuffix(r.File, want[i]+".tar.gz") {
				t.Errorf("%s on %s = %s, want a %s archive", pin.Runtime, host, r.File, want[i])
			}
		}
	}
	for _, host := range []Platform{{"Darwin", "x86_64"}, {"Linux", "armv7l"}, {"FreeBSD", "amd64"}, {}} {
		lookupFails(t, p, pins[0], host, host.String())
	}
}

func dotnetRID(rid string) string {
	return fmt.Sprintf(`{"name":"dotnet-sdk-%s.tar.gz","rid":"%s","url":"https://$HOST/dotnet-sdk-9.0.100-%s.tar.gz","hash":"%s"}`, rid, rid, rid, sum512)
}

// TestUpstreamFailuresAreErrors: none of these may end in some other version,
// and none may be mistaken for "not published".
func TestUpstreamFailuresAreErrors(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a redirect to http was followed")
	}))
	t.Cleanup(plain.Close)
	for name, h := range map[string]http.HandlerFunc{
		"server error":     func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"timeout":          func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"truncated":        func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[{"version":"go1.2`)) },
		"redirect to http": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, plain.URL, http.StatusFound) },
		"redirect loop":    func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, r.URL.Path, http.StatusFound) },
		"cut body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("["))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := serve(t, h)
			p.client.Timeout = 300 * time.Millisecond
			for _, pin := range []Pin{goPin(t, "1.27.5"), nodePin(t, "", ">=22"), dotnetPin(t, "9.0.100")} {
				if got := lookupFails(t, p, pin, linuxX64); strings.Contains(got, errUnlisted.Error()) {
					t.Errorf("%s: a failed read is reported as an unlisted release: %s", pin.Runtime, got)
				}
			}
		})
	}
	t.Run("endpoint is http", func(t *testing.T) {
		p := NewPublishers(Endpoints{Go: plain.URL}, time.Second)
		lookupFails(t, p, goPin(t, "1.27.5"), linuxX64, "https")
	})
}

func TestUnsafeUpstreamTextIsRefused(t *testing.T) {
	for _, name := range []string{"go1.27.5;id.tar.gz", "$(id)", "../go.tar.gz", "-go.tar.gz", "a b", ""} {
		list := `[{"version":"go1.27.5","files":[{"filename":"` + name + `","os":"linux","arch":"amd64","kind":"archive","sha256":"` + sum256 + `"}]}]`
		lookupFails(t, publisher(t, map[string]string{"/go/": list}), goPin(t, "1.27.5"), linuxX64, "file name")
	}
	for _, u := range []string{"http://x.example/sdk.tar.gz", "https://x.example/a;b/sdk.tar.gz", "https://x.example/$(id)/sdk.tar.gz",
		"https://user:pw@x.example/sdk.tar.gz", "https://x.example/'/sdk.tar.gz"} {
		meta := `{"releases":[{"sdks":[{"version":"9.0.100","files":[{"name":"s.tar.gz","rid":"linux-x64","url":"` + u + `","hash":"` + sum512 + `"}]}]}]}`
		lookupFails(t, publisher(t, map[string]string{"/dotnet/9.0/releases.json": meta}), dotnetPin(t, "9.0.100"), linuxX64, "https URL")
	}
}

func TestLookupRefusesARuntimeItDoesNotKnow(t *testing.T) {
	lookupFails(t, publisher(t, nil), Pin{Runtime: "ruby", Text: "3"}, linuxX64, "ruby")
}

func TestDefaultEndpointsAreHTTPS(t *testing.T) {
	e := DefaultEndpoints()
	for _, u := range []string{e.Go, e.Node, e.Dotnet} {
		if !strings.HasPrefix(u, "https://") || strings.HasSuffix(u, "/") {
			t.Errorf("endpoint %q: want https and no trailing slash", u)
		}
	}
}
