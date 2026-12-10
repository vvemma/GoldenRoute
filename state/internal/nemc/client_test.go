package nemc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".xml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testClient(log *slog.Logger, f roundTripFunc) *Client {
	c := NewClient("key+test/=", log)
	c.http.Transport = f
	return c
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestStatuses(t *testing.T) {
	var logs bytes.Buffer
	c := testClient(slog.New(slog.NewTextHandler(&logs, nil)), func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if q.Get("serviceKey") != "key+test/=" || q.Get("pageNo") != "1" || q.Get("numOfRows") != "100" {
			t.Errorf("query: %v", q)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "getEgytListInfoInqire"):
			if q.Get("Q0") != "서울특별시" {
				t.Error("missing Q0")
			}
			return reply(200, fixture(t, "hospitals")), nil
		case strings.HasSuffix(r.URL.Path, "getEmrrmRltmUsefulSckbdInfoInqire"):
			if q.Get("STAGE1") != "서울특별시" {
				t.Error("missing STAGE1")
			}
			return reply(200, fixture(t, "beds")), nil
		}
		t.Fatalf("unexpected path: %s", r.URL.Path)
		return nil, nil
	})
	hospitals, err := c.Hospitals(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := c.Statuses(context.Background(), hospitals)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 {
		t.Fatalf("statuses: %+v", statuses)
	}
	s := statuses[0]
	if s.HospitalID != "TEST001" || s.Name != "가상 응급의료기관" || s.Lat != 37.5 || s.Lng != 127 || s.AvailableBeds == nil || *s.AvailableBeds != 4 || s.Capacity != 0 || s.At == 0 ||
		!reflect.DeepEqual(s.Capabilities, []string{"CT", "ANGIOGRAPHY", "ECMO", "VENTILATOR"}) {
		t.Fatalf("status: %+v", s)
	}
	if statuses[1].AvailableBeds == nil || *statuses[1].AvailableBeds != 0 || !strings.Contains(logs.String(), "과밀") {
		t.Fatalf("negative capacity/log: %+v %s", statuses[1], logs.String())
	}
}

func TestServiceKeyUnescape(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tt := range []struct {
		name, input, want string
	}{
		{name: "encoded key", input: "key%2Bpart%2Fend", want: "key+part/end"},
		{name: "invalid escape uses original", input: "key%ZZpart", want: "key%ZZpart"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := NewClient(tt.input, logger)
			var got string
			c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				got = r.URL.Query().Get("serviceKey")
				return reply(200, `<response><header><resultCode>00</resultCode></header><body><items><item><hpid>TEST001</hpid></item></items><totalCount>1</totalCount></body></response>`), nil
			})
			if _, err := c.pages(context.Background(), "test", "Q0"); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("serviceKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPagesAndErrors(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Run("pagination", func(t *testing.T) {
		calls := 0
		c := testClient(logger, func(r *http.Request) (*http.Response, error) {
			calls++
			return reply(200, fmt.Sprintf(`<response><header><resultCode>00</resultCode></header><body><items><item><hpid>TEST%03d</hpid></item></items><totalCount>2</totalCount></body></response>`, calls)), nil
		})
		items, err := c.pages(context.Background(), "test", "Q0")
		if err != nil || len(items) != 2 || calls != 2 {
			t.Fatalf("items=%v calls=%d err=%v", items, calls, err)
		}
	})
	for name, resp := range map[string]*http.Response{
		"server":        reply(500, ""),
		"empty":         reply(200, ""),
		"invalid key":   reply(200, `<response><header><resultCode>30</resultCode></header></response>`),
		"gateway error": reply(200, `<OpenAPI_ServiceResponse><cmmMsgHeader><returnReasonCode>30</returnReasonCode></cmmMsgHeader></OpenAPI_ServiceResponse>`),
		"empty items":   reply(200, `<response><header><resultCode>00</resultCode></header><body><totalCount>0</totalCount></body></response>`),
	} {
		t.Run(name, func(t *testing.T) {
			c := testClient(logger, func(*http.Request) (*http.Response, error) { return resp, nil })
			if _, err := c.Hospitals(context.Background()); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestMissingBedsAreNotPublished(t *testing.T) {
	c := testClient(slog.New(slog.NewTextHandler(io.Discard, nil)), func(*http.Request) (*http.Response, error) {
		return reply(200, `<response><header><resultCode>00</resultCode></header><body><items><item><hpid>TEST001</hpid><hvec/></item></items><totalCount>1</totalCount></body></response>`), nil
	})
	if _, err := c.Statuses(context.Background(), map[string]Hospital{"TEST001": {}}); err == nil {
		t.Fatal("expected missing beds error")
	}
}
