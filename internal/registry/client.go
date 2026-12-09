// Package registry wraps go-containerregistry with the operations the
// promoter needs: paginated catalog and tag listing, digest lookups, and
// manifest copies that keep multi-architecture indexes and artifacts intact.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// DefaultPageSize is the number of entries requested per catalog or tag page.
const DefaultPageSize = 1000

// maxListResponse caps the size of one listing page.
const maxListResponse = 64 << 20

// Options configure a Client.
type Options struct {
	// Host is the registry host, for example example-dev.azurecr.io.
	Host string
	// Insecure uses plain HTTP.
	Insecure bool
	// Auth authenticates requests.
	Auth authn.Authenticator
	// Retries is the number of attempts for a failing request.
	Retries int
	// UserAgent is added to every request.
	UserAgent string
	// Transport is the base HTTP transport; nil means http.DefaultTransport.
	Transport http.RoundTripper
	// PageSize overrides DefaultPageSize.
	PageSize int
}

// Client talks to one registry.
type Client struct {
	reg      name.Registry
	auth     authn.Authenticator
	base     http.RoundTripper
	opts     []remote.Option
	puller   *remote.Puller
	pusher   *remote.Pusher
	pageSize int
	nameOpts []name.Option
	ua       string
}

// New returns a Client for o.Host.
func New(o Options) (*Client, error) {
	var nameOpts []name.Option
	if o.Insecure {
		nameOpts = append(nameOpts, name.Insecure)
	}
	reg, err := name.NewRegistry(o.Host, nameOpts...)
	if err != nil {
		return nil, fmt.Errorf("registry %q: %w", o.Host, err)
	}
	if o.Auth == nil {
		o.Auth = authn.Anonymous
	}
	if o.Transport == nil {
		o.Transport = remote.DefaultTransport
	}
	if o.Retries < 1 {
		o.Retries = 1
	}
	if o.PageSize < 1 {
		o.PageSize = DefaultPageSize
	}
	backoff := remote.Backoff{Duration: time.Second, Factor: 2.0, Jitter: 0.1, Steps: o.Retries}
	opts := []remote.Option{
		remote.WithAuth(o.Auth),
		remote.WithTransport(o.Transport),
		remote.WithRetryBackoff(backoff),
		remote.WithRetryStatusCodes(http.StatusRequestTimeout, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout),
		remote.WithPageSize(o.PageSize),
	}
	if o.UserAgent != "" {
		opts = append(opts, remote.WithUserAgent(o.UserAgent))
	}
	puller, err := remote.NewPuller(opts...)
	if err != nil {
		return nil, err
	}
	pusher, err := remote.NewPusher(opts...)
	if err != nil {
		return nil, err
	}
	return &Client{
		reg: reg, auth: o.Auth, base: o.Transport, opts: opts,
		puller: puller, pusher: pusher, pageSize: o.PageSize, nameOpts: nameOpts, ua: o.UserAgent,
	}, nil
}

// Host returns the registry host.
func (c *Client) Host() string { return c.reg.RegistryStr() }

// Repository returns a reference to repo in this registry.
func (c *Client) Repository(repo string) (name.Repository, error) {
	return name.NewRepository(c.reg.RegistryStr()+"/"+repo, c.nameOpts...)
}

// RemoteOptions returns the go-containerregistry options this client uses,
// bound to ctx, for callers such as the signature gate.
func (c *Client) RemoteOptions(ctx context.Context) []remote.Option {
	return append(append([]remote.Option{}, c.opts...), remote.WithContext(ctx))
}

// Repositories lists every repository in the registry.
func (c *Client) Repositories(ctx context.Context) ([]string, error) {
	u := url.URL{Scheme: c.reg.Scheme(), Host: c.reg.RegistryStr(), Path: "/v2/_catalog"}
	scopes := []string{c.reg.Scope(transport.PullScope)}
	return c.list(ctx, u, scopes, func(b []byte) ([]string, error) {
		var page struct {
			Repositories []string `json:"repositories"`
		}
		err := json.Unmarshal(b, &page)
		return page.Repositories, err
	})
}

// Tags lists every tag of repo. A repository that does not exist has no tags.
func (c *Client) Tags(ctx context.Context, repo string) ([]string, error) {
	r, err := c.Repository(repo)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: c.reg.Scheme(), Host: c.reg.RegistryStr(), Path: "/v2/" + repo + "/tags/list"}
	tags, err := c.list(ctx, u, []string{r.Scope(transport.PullScope)}, func(b []byte) ([]string, error) {
		var page struct {
			Tags []string `json:"tags"`
		}
		err := json.Unmarshal(b, &page)
		return page.Tags, err
	})
	if IsNotFound(err) {
		return nil, nil
	}
	return tags, err
}

// list walks a paginated listing. It follows the Link header when the
// registry sends one, as the distribution spec describes. A registry that
// returns a full page without a Link header is asked for the next page with
// the last entry as the cursor, which covers registries that paginate but do
// not send the header.
func (c *Client) list(ctx context.Context, start url.URL, scopes []string, parse func([]byte) ([]string, error)) ([]string, error) {
	rt, err := transport.NewWithContext(ctx, c.reg, c.auth, c.base, scopes)
	if err != nil {
		return nil, err
	}
	rt = transport.NewRetry(rt)
	if c.ua != "" {
		rt = transport.NewUserAgent(rt, c.ua)
	}
	client := &http.Client{Transport: rt}

	q := start.Query()
	q.Set("n", strconv.Itoa(c.pageSize))
	start.RawQuery = q.Encode()
	next := start.String()

	var all []string
	seen := map[string]bool{}
	for next != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if err := transport.CheckError(resp, http.StatusOK); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxListResponse))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		entries, err := parse(body)
		if err != nil {
			return nil, fmt.Errorf("decoding %s: %w", req.URL.Path, err)
		}

		progressed := false
		for _, e := range entries {
			if !seen[e] {
				seen[e] = true
				all = append(all, e)
				progressed = true
			}
		}

		next = ""
		if link := resp.Header.Get("Link"); link != "" {
			u, err := nextLink(req.URL, link)
			if err != nil {
				return nil, err
			}
			if u != nil {
				next = u.String()
			}
		} else if len(entries) >= c.pageSize && progressed {
			u := start
			q := u.Query()
			q.Set("last", entries[len(entries)-1])
			u.RawQuery = q.Encode()
			next = u.String()
		}
		if !progressed {
			break
		}
	}
	return all, nil
}

// nextLink parses `<url>; rel="next"` and refuses a link to another host.
func nextLink(base *url.URL, header string) (*url.URL, error) {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, "<") {
			continue
		}
		end := strings.Index(part, ">")
		if end < 0 {
			return nil, fmt.Errorf("malformed Link header %q", header)
		}
		if params := part[end+1:]; params != "" && !strings.Contains(params, `rel="next"`) && !strings.Contains(params, "rel=next") {
			continue
		}
		u, err := url.Parse(part[1:end])
		if err != nil {
			return nil, fmt.Errorf("malformed Link header %q: %w", header, err)
		}
		u = base.ResolveReference(u)
		if u.Host != base.Host || u.Scheme != base.Scheme {
			return nil, fmt.Errorf("refusing pagination link to another host: %s", u.Redacted())
		}
		return u, nil
	}
	return nil, nil
}

// Head returns the descriptor for ref, or nil if it does not exist.
func (c *Client) Head(ctx context.Context, ref name.Reference) (*v1.Descriptor, error) {
	d, err := c.puller.Head(ctx, ref)
	if IsNotFound(err) {
		return nil, nil
	}
	return d, err
}

// Get fetches the manifest for ref.
func (c *Client) Get(ctx context.Context, ref name.Reference) (*remote.Descriptor, error) {
	return c.puller.Get(ctx, ref)
}

// Push writes t, with every manifest and blob it references, to ref. For an
// index that includes every child manifest, so multi-architecture images are
// copied intact and keep their digest.
func (c *Client) Push(ctx context.Context, ref name.Reference, t remote.Taggable) error {
	return c.pusher.Push(ctx, ref, t)
}

// Referrers lists the manifests whose subject is d, using the referrers API
// or, where the registry lacks it, the referrers tag schema.
func (c *Client) Referrers(ctx context.Context, d name.Digest) ([]v1.Descriptor, error) {
	idx, err := remote.Referrers(d, c.RemoteOptions(ctx)...)
	if err != nil {
		if IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	m, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	return m.Manifests, nil
}

// IsNotFound reports whether err means the repository or manifest does not exist.
func IsNotFound(err error) bool {
	var terr *transport.Error
	if !errors.As(err, &terr) {
		return false
	}
	if terr.StatusCode == http.StatusNotFound {
		return true
	}
	for _, d := range terr.Errors {
		switch d.Code {
		case transport.NameUnknownErrorCode, transport.ManifestUnknownErrorCode:
			return true
		}
	}
	return false
}
