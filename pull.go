// pull.go — batch image updates.
//
// `docker compose pull` on its own fetches newer images but leaves the running
// containers on the old ones until `up -d` recreates them, and doing that by
// hand for every project is the tedious part this command exists for:
//
//	serverctl pull -a             # pull and recreate every running project
//	serverctl pull -a --check     # only report which images are behind
//
// The check compares the digest each running container was pulled with
// against the digest the registry serves now, so no image is downloaded to
// answer the question.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"
)

type pullOpts struct {
	All    bool
	Check  bool
	DryRun bool
}

// pullFlags reads pull's own flags from anywhere on the line, leaving the rest
// (the optional project name) alone. Flags are simple words here, so this
// does not need the flag package.
func pullFlags(o *pullOpts, args []string) []string {
	var rest []string
	for _, a := range args {
		switch a {
		case "-a", "--all":
			o.All = true
		case "--check":
			o.Check = true
		case "-n", "--dry-run":
			o.DryRun = true
		default:
			rest = append(rest, a)
		}
	}
	return rest
}

func cmdPull(reg *Registry, name string, o pullOpts) error {
	var suspect []string
	for _, p := range reg.Projects {
		if fixed := fixComposeFlagOrder(p.startCmd()); fixed != p.startCmd() {
			suspect = append(suspect, fmt.Sprintf("%s (%s)", p.Name, fixed))
		}
	}
	defer func() {
		if len(suspect) > 0 {
			fmt.Fprintf(os.Stderr,
				"note: these start commands put compose flags after the subcommand and will fail:\n  %s\nfix with: serverctl add DIR --name NAME --force --start 'CMD'\n",
				strings.Join(suspect, "\n  "))
		}
	}()

	var targets []*Project
	if o.All {
		for i := range reg.Projects {
			targets = append(targets, &reg.Projects[i])
		}
	} else {
		p, err := reg.resolve(name)
		if err != nil {
			return err
		}
		targets = []*Project{p}
	}

	sets := containerState(reg)
	var sel []*Project
	for _, p := range targets {
		if !isComposeProject(*p) {
			if o.All {
				continue
			}
			return fmt.Errorf("%s is not a docker compose project; pull only knows compose", p.Name)
		}
		if o.All && !hasRunning(sets[p.Name].cs) {
			continue
		}
		sel = append(sel, p)
	}
	if len(sel) == 0 {
		fmt.Println("Nothing running to update.")
		return nil
	}

	if o.Check {
		return pullCheck(sel, sets)
	}

	// A project whose running containers were all created from images built
	// on this machine has nothing a pull could change; say so once instead of
	// restating docker's "unable to find image" for each one.
	var behind, local []*Project
	for _, p := range sel {
		if !hasRunning(sets[p.Name].cs) {
			// Stopped: nothing to recreate, a pull is all there is to do.
			behind = append(behind, p)
			continue
		}
		state, _ := runningImageState(p, sets[p.Name].cs)
		switch state {
		case stLocal, stPinned:
			local = append(local, p)
		default:
			behind = append(behind, p)
		}
	}
	for _, p := range local {
		fmt.Printf("Skipped %s (no registry image to update)\n", p.Name)
	}
	if len(behind) == 0 {
		return nil
	}

	var failed []string
	for _, p := range behind {
		if err := pullProject(p, hasRunning(sets[p.Name].cs), o.DryRun); err != nil {
			fmt.Fprintf(os.Stderr, "serverctl: %s: %v\n", p.Name, err)
			failed = append(failed, p.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d projects failed: %s", len(failed), len(behind), strings.Join(failed, " "))
	}
	return nil
}

func hasRunning(cs []container) bool {
	for _, c := range cs {
		if c.State == "running" {
			return true
		}
	}
	return false
}

// runningImageState asks the registry about the project's first running
// container that was pulled from one. An image built here, or pinned by
// digest, has nothing to update.
func runningImageState(p *Project, cs []container) (string, string) {
	names := runningNames(cs)
	if len(names) == 0 {
		return stLocal, ""
	}
	imgs, err := containerImages(names)
	if err != nil {
		return stUnknown, ""
	}
	remote := newDigestCache()
	state, note := stLocal, "built or imported locally"
	for _, n := range names {
		if img, ok := imgs[n]; ok && img.digest != "" {
			state, note = remote.check(img)
			break
		}
	}
	return state, note
}

func runningNames(cs []container) []string {
	var names []string
	for _, c := range cs {
		if c.State == "running" {
			names = append(names, c.Name)
		}
	}
	return names
}

// pullProject fetches new images and, when containers were already running,
// recreates them so the update actually takes effect.
func pullProject(p *Project, recreate, dryRun bool) error {
	base := p.composeBase()
	if base == "" {
		return errors.New("not a compose project")
	}
	pull := base + " pull"
	up := base + " up -d"
	if dryRun {
		fmt.Printf("would run in %s: %s\n", p.Dir, pull)
		if recreate {
			fmt.Printf("would run in %s: %s\n", p.Dir, up)
		}
		return nil
	}
	fmt.Printf("==> %s: %s\n", p.Name, pull)
	if err := runIn(p, pull); err != nil {
		return err
	}
	if recreate {
		fmt.Printf("==> %s: %s\n", p.Name, up)
		if err := runIn(p, up); err != nil {
			return err
		}
	}
	fmt.Printf("Updated %s\n", p.Name)
	return nil
}

func runIn(p *Project, cmdLine string) error {
	cmd := exec.Command("sh", "-c", cmdLine)
	cmd.Dir = p.Dir
	cmd.Env = append(os.Environ(), "SERVERCTL_PROJECT="+p.Name)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// ---------------------------------------------------------------------------
// checking for updates

const (
	stCurrent = "up to date"
	stStale   = "update available"
	stLocal   = "local image"
	stPinned  = "pinned by digest"
	stUnknown = "unknown"
)

// imageCheck is one image of a running project and whether the registry has
// a newer one.
type imageCheck struct {
	project string
	ref     string
	state   string
	note    string
}

func pullCheck(sel []*Project, sets map[string]containerSet) error {
	var names []string
	for _, p := range sel {
		names = append(names, runningNames(sets[p.Name].cs)...)
	}
	imgs, err := containerImages(names)
	if err != nil {
		return fmt.Errorf("cannot ask docker for images: %v", err)
	}

	remote := newDigestCache()
	var checks []imageCheck
	seen := map[string]bool{}
	for _, p := range sel {
		for _, cname := range runningNames(sets[p.Name].cs) {
			img, ok := imgs[cname]
			if !ok || seen[p.Name+"\x00"+img.ref] {
				continue
			}
			seen[p.Name+"\x00"+img.ref] = true
			state, note := remote.check(img)
			checks = append(checks, imageCheck{p.Name, img.ref, state, note})
		}
	}
	if len(checks) == 0 {
		fmt.Println("No running containers with images to check.")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tIMAGE\tSTATE")
	behind := 0
	for _, c := range checks {
		state := c.state
		if c.note != "" {
			state += " (" + c.note + ")"
		}
		if c.state == stStale {
			behind++
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", c.project, c.ref, state)
	}
	w.Flush()
	if behind > 0 {
		fmt.Printf("\n%d image(s) behind; update with `serverctl pull -a`\n", behind)
	}
	return nil
}

// digestSet remembers what the registry said, so an image shared by several
// containers costs one request and an offline run stays fast.
type digestSet struct {
	cache map[imageSource]digestAnswer
}

type digestAnswer struct {
	digest string
	err    error
}

func newDigestCache() *digestSet {
	return &digestSet{cache: map[imageSource]digestAnswer{}}
}

func (d *digestSet) check(img imageRef) (string, string) {
	if img.digest == "" {
		return stLocal, "built or imported locally"
	}
	src, ok := imageSourceFor(img.ref)
	if !ok {
		return stPinned, ""
	}
	ans, ok := d.cache[src]
	if !ok {
		ans.digest, ans.err = remoteDigest(src)
		d.cache[src] = ans
	}
	if ans.err != nil {
		return stUnknown, "registry unreachable"
	}
	if sameDigest(ans.digest, img.digest) {
		return stCurrent, ""
	}
	return stStale, ""
}

func sameDigest(a, b string) bool {
	if i := strings.Index(a, "@"); i >= 0 {
		a = a[i+1:]
	}
	if i := strings.Index(b, "@"); i >= 0 {
		b = b[i+1:]
	}
	return a != "" && a == b
}

// imageSource is where to ask for an image's current digest.
type imageSource struct {
	host string // registry API host
	repo string // repository path, e.g. library/nginx
	tag  string
}

// imageSourceFor splits "ghcr.io/a/b:1" or "nginx" into registry coordinates.
// false means the reference is pinned by digest: pulling it again cannot
// change what runs.
func imageSourceFor(ref string) (imageSource, bool) {
	if strings.Contains(ref, "@") {
		return imageSource{}, false
	}
	ref = strings.TrimPrefix(ref, "docker.io/")
	tag := "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		tag = ref[i+1:]
		ref = ref[:i]
	}
	return imageSource{host: registryHost(ref), repo: repoPath(ref), tag: tag}, true
}

func registryHost(ref string) string {
	if i := strings.Index(ref, "/"); i > 0 {
		first := ref[:i]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			if first == "docker.io" || first == "index.docker.io" {
				return "registry-1.docker.io"
			}
			return first
		}
	}
	return "registry-1.docker.io"
}

func repoPath(ref string) string {
	host := registryHost(ref)
	if host == "registry-1.docker.io" {
		// Docker Hub refs may or may not spell the host out.
		ref = strings.TrimPrefix(ref, "docker.io/")
		if !strings.Contains(ref, "/") {
			ref = "library/" + ref
		}
		return ref
	}
	if i := strings.Index(ref, "/"); i > 0 {
		return ref[i+1:]
	}
	return ref
}

var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

var registryClient = &http.Client{Timeout: 10 * time.Second}

// registryScheme is https everywhere except a registry on this machine, which
// in practice is a plain-http `docker run -p 5000:5000 registry`.
func registryScheme(host string) string {
	h := host
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	if h == "localhost" || strings.HasPrefix(h, "127.") || h == "::1" || h == "[::1]" {
		return "http"
	}
	return "https"
}

// remoteDigest is the digest the registry serves for this tag right now.
func remoteDigest(src imageSource) (string, error) {
	u := registryScheme(src.host) + "://" + src.host + "/v2/" + src.repo + "/manifests/" + src.tag
	token := ""
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequest("HEAD", u, nil)
		if err != nil {
			return "", err
		}
		for _, t := range manifestTypes {
			req.Header.Add("Accept", t)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := registryClient.Do(req)
		if err != nil {
			return "", err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			challenge := resp.Header.Get("WWW-Authenticate")
			resp.Body.Close()
			realm, params := parseChallenge(challenge)
			if realm == "" {
				return "", fmt.Errorf("%s: registry requires authentication", src.host)
			}
			if token, err = fetchToken(realm, params); err != nil {
				return "", err
			}
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s/%s:%s: HTTP %d", src.host, src.repo, src.tag, resp.StatusCode)
		}
		digest := resp.Header.Get("Docker-Content-Digest")
		if digest == "" {
			return "", errors.New("registry sent no digest")
		}
		return digest, nil
	}
	return "", errors.New("registry refused the token")
}

// parseChallenge reads `Bearer realm="...",service="...",scope="..."`.
func parseChallenge(h string) (string, url.Values) {
	h = strings.TrimSpace(h)
	if i := strings.Index(h, " "); i >= 0 {
		h = h[i+1:]
	}
	params := url.Values{}
	for _, part := range strings.Split(h, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		params.Set(strings.TrimSpace(k), strings.Trim(v, `"`))
	}
	return params.Get("realm"), params
}

func fetchToken(realm string, params url.Values) (string, error) {
	q := url.Values{}
	for _, k := range []string{"service", "scope"} {
		if v := params.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	u := realm
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	resp, err := registryClient.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Token   string `json:"token"`
		Access  string `json:"access_token"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body); err != nil {
		return "", err
	}
	switch {
	case body.Token != "":
		return body.Token, nil
	case body.Access != "":
		return body.Access, nil
	}
	return "", fmt.Errorf("token endpoint: %s", body.Message)
}
