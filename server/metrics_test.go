package main

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// InfluxDB line-protocol formatter tests (v5.13.0). The wire format
// is picky — a bad tag escape or missing space makes Influx reject
// the entire batch, which we've seen in other projects silently drop
// data for hours before someone notices. Cover the format
// exhaustively.

func TestLineProtocol_HostSample(t *testing.T) {
	var buf bytes.Buffer
	writeLineProtocol(&buf, metricSample{
		Measurement: "kvm_center_host",
		Tags:        map[string]string{"host_id": "host-a", "status": "online"},
		Fields: map[string]any{
			"cpu_usage": 12.34,
			"vm_count":  int64(4),
		},
		Timestamp: time.Unix(1_700_000_000, 0),
	})
	want := "kvm_center_host,host_id=host-a,status=online cpu_usage=12.34,vm_count=4i 1700000000000000000\n"
	if got := buf.String(); got != want {
		t.Errorf("line protocol mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestLineProtocol_TagKeyEscaping(t *testing.T) {
	var buf bytes.Buffer
	// Tags with spaces, commas, equals get escaped.
	writeLineProtocol(&buf, metricSample{
		Measurement: "vm",
		Tags:        map[string]string{"vm_name": "web server,prod"},
		Fields:      map[string]any{"n": int64(1)},
		Timestamp:   time.Unix(1, 0),
	})
	got := buf.String()
	if !strings.Contains(got, `vm_name=web\ server\,prod`) {
		t.Errorf("tag escaping failed: %s", got)
	}
}

func TestLineProtocol_StringField(t *testing.T) {
	var buf bytes.Buffer
	writeLineProtocol(&buf, metricSample{
		Measurement: "m",
		Fields:      map[string]any{"msg": `hi "there"`},
		Timestamp:   time.Unix(0, 0),
	})
	if !strings.Contains(buf.String(), `msg="hi \"there\""`) {
		t.Errorf("string field escaping failed: %s", buf.String())
	}
}

func TestLineProtocol_SortedOutput(t *testing.T) {
	// Unsorted map iteration would make tests flaky; verify stable
	// tag + field ordering.
	var a, b bytes.Buffer
	m := metricSample{
		Measurement: "m",
		Tags:        map[string]string{"b": "2", "a": "1"},
		Fields:      map[string]any{"z": int64(1), "y": int64(2)},
		Timestamp:   time.Unix(0, 0),
	}
	writeLineProtocol(&a, m)
	writeLineProtocol(&b, m)
	if a.String() != b.String() {
		t.Errorf("non-deterministic output:\n%q\n%q", a.String(), b.String())
	}
	// Keys sorted alphabetically in the output.
	line := a.String()
	if !strings.HasPrefix(line, "m,a=1,b=2 y=2i,z=1i ") {
		t.Errorf("keys not sorted: %s", line)
	}
}

func TestVMStateCode(t *testing.T) {
	cases := []struct{ in, want int64 }{
		{1, 1}, // running
		{2, 2}, // paused
		{0, 0}, // stopped
	}
	_ = cases // silence — the enum values are checked implicitly via vmStateCode below
	if vmStateCode("running") != 1 {
		t.Error("running should be 1")
	}
	if vmStateCode("stopped") != 0 {
		t.Error("stopped should be 0")
	}
	if vmStateCode("crashed") != -2 {
		t.Error("crashed should be -2")
	}
	if vmStateCode("weird") != -1 {
		t.Error("unknown should be -1")
	}
}

func TestLineProtocol_ValuesThatBreakTheBatch(t *testing.T) {
	for value, want := range map[string]string{
		"":          "m,b=1 n=1i 0\n",
		"a\nb":      "m,a=a\\ b,b=1 n=1i 0\n",
		`web\`:      "m,a=web,b=1 n=1i 0\n",
		`\\`:        "m,b=1 n=1i 0\n",
		`dom\web 1`: "m,a=dom\\web\\ 1,b=1 n=1i 0\n",
	} {
		var buf bytes.Buffer
		writeLineProtocol(&buf, metricSample{Measurement: "m", Tags: map[string]string{"a": value, "b": "1"}, Fields: map[string]any{"n": 1}, Timestamp: time.Unix(0, 0)})
		if got := buf.String(); got != want {
			t.Errorf("%q: got %q, want %q", value, got, want)
		}
	}
}

func TestMetricsNamesReachInfluxUnchanged(t *testing.T) {
	const org, bucket = "R&D + ops #1", "kvm%20 a=b?"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("org") != org || q.Get("bucket") != bucket || q.Get("precision") != "ns" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
	}))
	defer srv.Close()
	sample := metricSample{Measurement: "m", Fields: map[string]any{"n": 1}}
	if err := pushToInflux(&models.MetricsConfig{URL: srv.URL, Org: org, Bucket: bucket}, []metricSample{sample}); err != nil {
		t.Fatal(err)
	}
}

// One batch that Influx refuses must not keep the next ones from it.
func TestMetricsRefusedBatchIsNotSentAgain(t *testing.T) {
	arrived := make(chan struct{}, 1)
	bad := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "bad") {
			bad++
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		arrived <- struct{}{}
	}))
	defer srv.Close()
	s := newTestStore(t)
	s.SetMetricsConfig(&models.MetricsConfig{Enabled: true, URL: srv.URL, Org: "o", Bucket: "b", BatchSize: 1})
	s.startMetricsWorker(t.Context())
	s.queueSample(metricSample{Measurement: "bad", Fields: map[string]any{"n": 1}, Timestamp: time.Now()})
	for s.metricsConfigSnapshot().LastWriteError == "" {
		time.Sleep(5 * time.Millisecond)
	}
	s.queueSample(metricSample{Measurement: "good", Fields: map[string]any{"n": 1}, Timestamp: time.Now()})
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the next batch did not arrive")
	}
	if bad != 1 {
		t.Errorf("the refused batch was sent %d times", bad)
	}
}

// Fails under the race detector only. The metrics of a report are sent while live samples change the same VMs.
func TestLiveSamplesWhileAReportIsExported(t *testing.T) {
	s := NewStoreWithBackend(nil, t.TempDir()+"/state.json")
	for range 200 {
		if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", Timestamp: time.Now(),
			VMs: []models.VM{{UUID: "11111111-1111-4111-8111-111111111111", Name: "web", State: models.VMRunning}}}); err != nil {
			t.Fatal(err)
		}
		s.ApplyVMMetricSample("h1", "11111111-1111-4111-8111-111111111111", 12.5, 512)
	}
	if err := s.work.seal(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A live sample carries a double, and JSON cannot hold all of them.
func TestLiveSampleThatIsNoNumber(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	s := newTestStore(t)
	if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", Timestamp: time.Now(),
		VMs: []models.VM{{UUID: id, Name: "web", State: models.VMRunning}}}); err != nil {
		t.Fatal(err)
	}
	s.ApplyVMMetricSample("h1", id, 12.5, 512)
	for _, cpu := range []float64{math.Inf(1), math.Inf(-1), math.NaN(), -1} {
		s.ApplyVMMetricSample("h1", id, cpu, 512)
		if got := s.GetVMByUUID(id).CPUUsage; got != 12.5 {
			t.Errorf("%v is stored as %v", cpu, got)
		}
		if err := s.SaveChecked(); err != nil {
			t.Errorf("save after %v: %v", cpu, err)
		}
	}
}
