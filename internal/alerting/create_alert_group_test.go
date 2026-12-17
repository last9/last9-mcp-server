package alerting

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/utils"
)

type delayedLookupTransport struct {
	base           http.RoundTripper
	lookupDelay    time.Duration
	createDeadline chan time.Time
}

func (t delayedLookupTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/entities/list" {
		time.Sleep(t.lookupDelay)
	}
	if req.URL.Path == "/entities" {
		deadline, _ := req.Context().Deadline()
		t.createDeadline <- deadline
	}
	return t.base.RoundTrip(req)
}

type alertGroupServer struct {
	existing    string
	listStatus  int
	createCode  int
	createBody  string
	creates     atomic.Int32
	lookups     atomic.Int32
	createdWith atomic.Value
}

func (s *alertGroupServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/entities/list":
			s.lookups.Add(1)
			if s.listStatus != 0 {
				http.Error(w, `{"error":"lookup failed"}`, s.listStatus)
				return
			}
			_, _ = w.Write([]byte(`[{"entities":[` + s.existing + `]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/entities":
			s.creates.Add(1)
			s.createdWith.Store(string(body))
			code := s.createCode
			if code == 0 {
				code = http.StatusCreated
			}
			w.WriteHeader(code)
			_, _ = w.Write([]byte(s.createBody))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func callCreateAlertGroup(t *testing.T, s *alertGroupServer, args CreateAlertGroupArgs) (string, bool, error) {
	t.Helper()
	server := s.start(t)
	result, _, err := NewCreateAlertGroupHandler(server.Client(), createAlertFromChartTestConfig(server.URL))(context.Background(), nil, args)
	if err != nil {
		return "", false, err
	}
	return resultText(result), result.IsError, nil
}

func TestCreateAlertGroupSendsAlertManagerClass(t *testing.T) {
	tests := []struct {
		name     string
		args     CreateAlertGroupArgs
		wantBody string
		wantJSON string
	}{
		{"default data source", CreateAlertGroupArgs{Name: "  Checkout  "},
			`{"name":"Checkout","entity_class":"alert-manager"}`,
			`{"id":"entity-9","name":"Checkout","entity_class":"alert-manager"}`},
		{"explicit data source", CreateAlertGroupArgs{Name: "Checkout", DataSourceID: " ds-1 "},
			`{"name":"Checkout","entity_class":"alert-manager","data_source_id":"ds-1"}`,
			`{"id":"entity-9","name":"Checkout","entity_class":"alert-manager","data_source_id":"ds-1"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &alertGroupServer{existing: `{"id":"g-1","name":"Checkout API","entity_class":"alert-manager"}`, createBody: `{"id":"entity-9"}`}
			server := s.start(t)
			result, _, err := NewCreateAlertGroupHandler(server.Client(), createAlertFromChartTestConfig(server.URL))(context.Background(), nil, tt.args)
			if err != nil || result.IsError {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if got := s.createdWith.Load(); got != tt.wantBody {
				t.Fatalf("create body = %v, want %s", got, tt.wantBody)
			}
			text := resultText(result)
			if !strings.HasPrefix(text, tt.wantJSON) || !strings.Contains(text, "entity_id") || !strings.Contains(text, "do not call create_alert_group again") {
				t.Fatalf("text = %s", text)
			}
			assertAlertLinkMeta(t, result, expectedAlertLink{URL: "https://app.last9.io/v2/organizations/acme/alerting/groups?alertGroupNames=Checkout", Label: "Open alert group"})
		})
	}
}

func TestCreateAlertGroupLinkEncodesName(t *testing.T) {
	s := &alertGroupServer{createBody: `{"id":"entity-9"}`}
	server := s.start(t)
	result, _, err := NewCreateAlertGroupHandler(server.Client(), createAlertFromChartTestConfig(server.URL))(context.Background(), nil, CreateAlertGroupArgs{Name: "checkout & payments"})
	if err != nil || result.IsError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	assertAlertLinkMeta(t, result, expectedAlertLink{URL: "https://app.last9.io/v2/organizations/acme/alerting/groups?alertGroupNames=checkout+%26+payments", Label: "Open alert group"})
}

func TestCreateAlertGroupBlankNameMakesNoCall(t *testing.T) {
	for _, name := range []string{"", "  \t"} {
		s := &alertGroupServer{}
		text, isError, err := callCreateAlertGroup(t, s, CreateAlertGroupArgs{Name: name, DataSourceID: "ds-1"})
		if err != nil || !isError || text != "name is required" {
			t.Fatalf("name %q: text=%q isError=%v err=%v", name, text, isError, err)
		}
		if s.lookups.Load()+s.creates.Load() != 0 {
			t.Fatalf("name %q: made API calls for invalid input", name)
		}
	}
}

func TestCreateAlertGroupRefusesCaseInsensitiveDuplicate(t *testing.T) {
	s := &alertGroupServer{existing: `{"id":"g-1","name":" checkout ","entity_class":"alert-manager"}`}
	text, isError, err := callCreateAlertGroup(t, s, CreateAlertGroupArgs{Name: "Checkout"})
	if err != nil || !isError {
		t.Fatalf("text=%q isError=%v err=%v", text, isError, err)
	}
	for _, want := range []string{"already exists", "g-1", `"checkout"`, "entity_id"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text = %q, missing %q", text, want)
		}
	}
	if s.creates.Load() != 0 {
		t.Fatalf("POST /entities called %d times for a duplicate", s.creates.Load())
	}
}

func TestCreateAlertGroupLookupErrorStopsBeforeCreate(t *testing.T) {
	s := &alertGroupServer{listStatus: http.StatusInternalServerError}
	_, _, err := callCreateAlertGroup(t, s, CreateAlertGroupArgs{Name: "Checkout"})
	if err == nil || !strings.Contains(err.Error(), "Nothing was created.") {
		t.Fatalf("err = %v", err)
	}
	if s.creates.Load() != 0 {
		t.Fatalf("POST /entities called %d times after a failed lookup", s.creates.Load())
	}
}

func TestCreateAlertGroupLookupAndCreateShareWriteDeadline(t *testing.T) {
	s := &alertGroupServer{createBody: `{"id":"entity-9"}`}
	server := s.start(t)
	createDeadline := make(chan time.Time, 1)
	client := server.Client()
	client.Transport = delayedLookupTransport{
		base:           client.Transport,
		lookupDelay:    200 * time.Millisecond,
		createDeadline: createDeadline,
	}

	started := time.Now()
	result, _, err := NewCreateAlertGroupHandler(client, createAlertFromChartTestConfig(server.URL))(context.Background(), nil, CreateAlertGroupArgs{Name: "Checkout"})
	if err != nil || result.IsError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	deadline := <-createDeadline
	if latest := started.Add(alertWriteRequestTimeout + 25*time.Millisecond); deadline.After(latest) {
		t.Fatalf("create deadline = %s after handler start; want no later than %s", deadline.Sub(started), alertWriteRequestTimeout)
	}
}

func TestCreateAlertGroupMapsUpstreamErrors(t *testing.T) {
	for _, tt := range []struct {
		status     int
		wantText   string
		forbidText string
		wantError  bool
	}{
		{http.StatusBadRequest, "data_source_id", "list_datasources", false},
		{http.StatusUnprocessableEntity, "data_source_id", "list_datasources", false},
		{http.StatusForbidden, "editor or admin", "", false},
		{http.StatusInternalServerError, "", "", true},
	} {
		s := &alertGroupServer{createCode: tt.status, createBody: `{"error":"rejected"}`}
		text, isError, err := callCreateAlertGroup(t, s, CreateAlertGroupArgs{Name: "Checkout"})
		if tt.wantError {
			if err == nil {
				t.Fatalf("%d: want Go error, got text %q", tt.status, text)
			}
			continue
		}
		if err != nil || !isError || !strings.Contains(text, tt.wantText) || tt.forbidText != "" && strings.Contains(text, tt.forbidText) || !strings.Contains(text, "rejected") {
			t.Fatalf("%d: text=%q isError=%v err=%v", tt.status, text, isError, err)
		}
	}
}

func TestCreateAlertGroupUnusableResponseIsUnknownOutcome(t *testing.T) {
	for _, body := range []string{`{}`, `{"id":"  "}`} {
		s := &alertGroupServer{createBody: body}
		_, _, err := callCreateAlertGroup(t, s, CreateAlertGroupArgs{Name: "Checkout"})
		var unknown *utils.WriteOutcomeUnknownError
		if !errors.As(err, &unknown) {
			t.Fatalf("body %s: err = %v, want WriteOutcomeUnknownError", body, err)
		}
	}
}
