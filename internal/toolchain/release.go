package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// Platform is a host's operating system and machine, as `uname -s` and
// `uname -m` print them.
type Platform struct{ OS, Arch string }

func (p Platform) String() string { return p.OS + "/" + p.Arch }

// platformNames is how each publisher spells a platform.
type platformNames struct{ goOS, goArch, node, dotnet string }

var platforms = map[Platform]platformNames{
	{"Linux", "x86_64"}:  {"linux", "amd64", "linux-x64", "linux-x64"},
	{"Linux", "aarch64"}: {"linux", "arm64", "linux-arm64", "linux-arm64"},
	{"Darwin", "arm64"}:  {"darwin", "arm64", "darwin-arm64", "osx-arm64"},
}

// Release is one archive to install, with the checksum its publisher lists.
type Release struct {
	Runtime Runtime
	Version string
	File    string // the archive's name
	URL     string // always https
	Algo    string // "sha256" or "sha512"
	Sum     string // lower-case hex
}

// Releases turns a pin into the release to install on a platform. It is an
// interface so internal/cmd can hold one, and stub it, without net/http.
type Releases interface {
	Lookup(ctx context.Context, pin Pin, host Platform) (Release, error)
}

// Endpoints are the publishers' base URLs. Tests point them at httptest.
type Endpoints struct {
	Go     string // the download list, and the archives under it
	Node   string // index.json, and one directory per release
	Dotnet string // the release metadata, one directory per channel
}

// DefaultEndpoints are the publishers' own sites.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		Go:     "https://go.dev/dl",
		Node:   "https://nodejs.org/dist",
		Dotnet: "https://builds.dotnet.microsoft.com/dotnet/release-metadata",
	}
}

// maxListing caps a publisher's response; the largest is a few MB.
const maxListing = 32 << 20

// Publishers is the live Releases. Every failure is an error: a list that
// cannot be read never falls back to another version.
type Publishers struct {
	endpoints Endpoints
	client    *http.Client
}

// NewPublishers returns a lookup with a timeout for each request.
func NewPublishers(e Endpoints, timeout time.Duration) *Publishers {
	return &Publishers{endpoints: e, client: &http.Client{Timeout: timeout, CheckRedirect: httpsOnly}}
}

// httpsOnly refuses a redirect that leaves https: the checksum that vouches for
// the archive comes from these responses, so nothing else would notice a
// changed one.
func httpsOnly(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing a redirect to %s, which is not https", req.URL.Redacted())
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// Lookup finds the release pin asks for on host.
func (p *Publishers) Lookup(ctx context.Context, pin Pin, host Platform) (Release, error) {
	names, ok := platforms[host]
	if !ok {
		return Release{}, fmt.Errorf("dross installs no runtimes on %s", host)
	}
	var (
		r   Release
		err error
	)
	switch pin.Runtime {
	case Go:
		r, err = p.goRelease(ctx, pin, names)
	case Node:
		r, err = p.nodeRelease(ctx, pin, names)
	case Dotnet:
		r, err = p.dotnetRelease(ctx, pin, names)
	default:
		err = errors.New("dross cannot install this runtime")
	}
	if err == nil {
		r.Runtime = pin.Runtime
		r.Sum = strings.ToLower(r.Sum)
		err = r.check()
	}
	if err != nil {
		return Release{}, fmt.Errorf("%s %s (pinned in %s): %w", pin.Runtime, pin.Text, pin.File, err)
	}
	return r, nil
}

var (
	safeFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	safeURLRE  = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:\d+)?/[A-Za-z0-9._~/+-]+$`)
	sumREs     = map[string]*regexp.Regexp{
		"sha256": regexp.MustCompile(`^[0-9a-f]{64}$`),
		"sha512": regexp.MustCompile(`^[0-9a-f]{128}$`),
	}
)

// check refuses a release whose upstream text is not plain enough to go into a
// shell script, or that nothing could be verified against.
func (r Release) check() error {
	if !safeFileRE.MatchString(r.File) {
		return fmt.Errorf("the publisher's file name %q is not one dross will use", r.File)
	}
	if !safeURLRE.MatchString(r.URL) {
		return fmt.Errorf("the publisher's address %q for %s is not a plain https URL", r.URL, r.File)
	}
	if re := sumREs[r.Algo]; re == nil || !re.MatchString(r.Sum) {
		return fmt.Errorf("the publisher lists no usable %s checksum for %s", r.Algo, r.File)
	}
	return nil
}

// errUnlisted is a pin no published release meets.
var errUnlisted = errors.New("its publisher lists no such release")

// errNotFound marks a 404: for a page named after a version, that version is
// not published.
var errNotFound = errors.New("not found")

func (p *Publishers) get(ctx context.Context, u string) ([]byte, error) {
	parsed, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	if parsed.Scheme != "https" {
		return nil, fmt.Errorf("refusing %s, which is not https", parsed.Redacted())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err // http.Client's errors name the method and URL
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("GET %s: %w", u, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListing))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	return body, nil
}

func (p *Publishers) getJSON(ctx context.Context, u string, into any) error {
	body, err := p.get(ctx, u)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("%s: %w", u, err)
	}
	return nil
}

// goListing is one release in go.dev's download list.
type goListing struct {
	Version string   `json:"version"`
	Files   []goFile `json:"files"`
}

type goFile struct {
	Filename string `json:"filename"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Kind     string `json:"kind"`
	SHA256   string `json:"sha256"`
}

func (p *Publishers) goRelease(ctx context.Context, pin Pin, on platformNames) (Release, error) {
	var list []goListing
	// Without include=all the list holds only the two supported releases.
	if err := p.getJSON(ctx, p.endpoints.Go+"/?mode=json&include=all", &list); err != nil {
		return Release{}, err
	}
	var best goListing
	for _, r := range list {
		if pin.Satisfies(r.Version) && (best.Version == "" || goversion.Compare(r.Version, best.Version) > 0) {
			best = r
		}
	}
	if best.Version == "" {
		return Release{}, errUnlisted
	}
	version := strings.TrimPrefix(best.Version, "go")
	for _, f := range best.Files {
		if f.OS == on.goOS && f.Arch == on.goArch && f.Kind == "archive" {
			return Release{Version: version, File: f.Filename, URL: p.endpoints.Go + "/" + f.Filename, Algo: "sha256", Sum: f.SHA256}, nil
		}
	}
	return Release{}, fmt.Errorf("go.dev lists no archive of Go %s for %s/%s", version, on.goOS, on.goArch)
}

// nodeListing is one release in nodejs.org's index.
type nodeListing struct {
	Version string `json:"version"`
}

func (p *Publishers) nodeRelease(ctx context.Context, pin Pin, on platformNames) (Release, error) {
	version, ok := pin.Exact()
	if !ok {
		var err error
		if version, err = p.pickNode(ctx, pin); err != nil {
			return Release{}, err
		}
	}
	dir := p.endpoints.Node + "/v" + version
	file := "node-v" + version + "-" + on.node + ".tar.gz"
	sums, err := p.get(ctx, dir+"/SHASUMS256.txt")
	if errors.Is(err, errNotFound) {
		return Release{}, errUnlisted
	}
	if err != nil {
		return Release{}, err
	}
	for _, line := range strings.Split(string(sums), "\n") {
		if sum, name, _ := strings.Cut(line, " "); strings.TrimSpace(name) == file {
			return Release{Version: version, File: file, URL: dir + "/" + file, Algo: "sha256", Sum: sum}, nil
		}
	}
	return Release{}, fmt.Errorf("the checksum list for Node %s has no %s", version, file)
}

// pickNode returns the newest release of the lowest major the pin allows
// (locked decision node_range): a range open at the top must not jump to a new
// major because one came out.
func (p *Publishers) pickNode(ctx context.Context, pin Pin) (string, error) {
	var index []nodeListing
	if err := p.getJSON(ctx, p.endpoints.Node+"/index.json", &index); err != nil {
		return "", err
	}
	var best triple
	for _, r := range index {
		v, ok := parseRelease(r.Version)
		if !ok || !pin.Satisfies(r.Version) {
			continue
		}
		if best == (triple{}) || v[0] < best[0] || v[0] == best[0] && v.cmp(best) > 0 {
			best = v
		}
	}
	if best == (triple{}) {
		return "", errUnlisted
	}
	return best.String(), nil
}

// dotnetChannel is .NET's release metadata for one channel, such as 9.0. A
// release lists its SDKs under sdks; the oldest ones have only sdk.
type dotnetChannel struct {
	Releases []dotnetRelease `json:"releases"`
}

type dotnetRelease struct {
	SDK  dotnetSDK   `json:"sdk"`
	SDKs []dotnetSDK `json:"sdks"`
}

type dotnetSDK struct {
	Version string       `json:"version"`
	Files   []dotnetFile `json:"files"`
}

type dotnetFile struct {
	Name string `json:"name"`
	RID  string `json:"rid"`
	URL  string `json:"url"`
	Hash string `json:"hash"`
}

func (p *Publishers) dotnetRelease(ctx context.Context, pin Pin, on platformNames) (Release, error) {
	version, _ := pin.Exact()
	parts := strings.SplitN(version, ".", 3)
	if len(parts) != 3 {
		return Release{}, errUnlisted
	}
	var channel dotnetChannel
	err := p.getJSON(ctx, p.endpoints.Dotnet+"/"+parts[0]+"."+parts[1]+"/releases.json", &channel)
	if errors.Is(err, errNotFound) {
		return Release{}, errUnlisted
	}
	if err != nil {
		return Release{}, err
	}
	for _, r := range channel.Releases {
		for _, sdk := range append(r.SDKs, r.SDK) {
			if sdk.Version != version {
				continue
			}
			for _, f := range sdk.Files {
				if f.RID == on.dotnet && strings.HasSuffix(f.Name, ".tar.gz") {
					// The listed name leaves the version out; the URL's has it.
					return Release{Version: version, File: path.Base(f.URL), URL: f.URL, Algo: "sha512", Sum: f.Hash}, nil
				}
			}
			return Release{}, fmt.Errorf(".NET lists no SDK %s archive for %s", version, on.dotnet)
		}
	}
	return Release{}, errUnlisted
}
