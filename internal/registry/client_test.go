package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// pager serves a catalog of names, paginated with n and last. With link set
// it sends a Link header; without it the client must fall back to the cursor.
func pager(t *testing.T, names []string, link bool, requests *int) *httptest.Server {
	t.Helper()
	sort.Strings(names)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		*requests++
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		last := r.URL.Query().Get("last")
		start := sort.SearchStrings(names, last)
		if last != "" && start < len(names) && names[start] == last {
			start++
		}
		end := min(start+n, len(names))
		page := names[start:end]
		if link && end < len(names) {
			q := url.Values{"n": {strconv.Itoa(n)}, "last": {page[len(page)-1]}}
			w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, r.URL.Path, q.Encode()))
		}
		key := "repositories"
		if strings.HasSuffix(r.URL.Path, "/tags/list") {
			key = "tags"
		}
		_ = json.NewEncoder(w).Encode(map[string][]string{key: page})
	}))
}

func names(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("repo-%03d", i)
	}
	return out
}

func TestPagination(t *testing.T) {
	for _, link := range []bool{true, false} {
		t.Run(fmt.Sprintf("link=%v", link), func(t *testing.T) {
			var requests int
			want := names(23)
			srv := pager(t, want, link, &requests)
			defer srv.Close()
			c, err := New(Options{Host: strings.TrimPrefix(srv.URL, "http://"), Insecure: true, PageSize: 5})
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.Repositories(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("got %d entries %v", len(got), got)
			}
			if requests != 5 {
				t.Errorf("requests = %d, want 5", requests)
			}
			tags, err := c.Tags(context.Background(), "team/app")
			if err != nil || len(tags) != 23 {
				t.Errorf("tags: %d %v", len(tags), err)
			}
		})
	}
}

func TestNextLinkRejectsOtherHost(t *testing.T) {
	base, _ := url.Parse("https://example-dev.azurecr.io/v2/_catalog?n=5")
	if _, err := nextLink(base, `<https://evil.example.com/v2/_catalog?last=x>; rel="next"`); err == nil {
		t.Fatal("expected an error for a link to another host")
	}
	u, err := nextLink(base, `</v2/_catalog?last=x&n=5>; rel="next"`)
	if err != nil || u.String() != "https://example-dev.azurecr.io/v2/_catalog?last=x&n=5" {
		t.Fatalf("nextLink = %v, %v", u, err)
	}
}

func TestOperationsAgainstInMemoryRegistry(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	c, err := New(Options{Host: host, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}

	tags, err := c.Tags(ctx, "missing/repo")
	if err != nil || len(tags) != 0 {
		t.Fatalf("missing repo: %v %v", tags, err)
	}

	img, _ := random.Image(64, 1)
	ref, _ := name.ParseReference(host+"/team/app:1.0", name.Insecure)
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	d, err := c.Head(ctx, ref)
	if err != nil || d == nil {
		t.Fatalf("Head: %v %v", d, err)
	}
	missing, _ := name.ParseReference(host+"/team/app:2.0", name.Insecure)
	if d, err := c.Head(ctx, missing); err != nil || d != nil {
		t.Fatalf("Head(missing) = %v, %v; want nil, nil", d, err)
	}

	desc, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	dst, _ := c.Repository("released/team/app")
	if err := c.Push(ctx, dst.Tag("1.0"), desc); err != nil {
		t.Fatal(err)
	}
	got, err := c.Head(ctx, dst.Tag("1.0"))
	if err != nil || got.Digest != d.Digest {
		t.Fatalf("copied digest %v, want %v (%v)", got, d.Digest, err)
	}

	repos, err := c.Repositories(ctx)
	sort.Strings(repos)
	if err != nil || strings.Join(repos, ",") != "released/team/app,team/app" {
		t.Fatalf("Repositories = %v, %v", repos, err)
	}

	refs, err := c.Referrers(ctx, dst.Digest(d.Digest.String()))
	if err != nil || len(refs) != 0 {
		t.Fatalf("Referrers = %v, %v", refs, err)
	}
}
