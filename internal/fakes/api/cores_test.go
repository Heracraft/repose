package api

import (
	"testing"

	"github.com/heracraft/repose/internal/api/scheduler"
)

// The fake's samples and project carry cores as the api's do (DECISIONS
// I-1902): each point's cores unclamped while cpu stays clamped at 1,
// ceiling_vcpus at the class's burst ceiling (the fake's fleet bursts),
// and the project's cores_used equal to the newest point.
func TestCoresFake(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p := mkProject(t, f, tok, "burst", "")
	hour := make([]float64, 60)
	for i := range hour {
		hour[i] = 0.2
	}
	hour[58], hour[59] = 5.9, 5.94
	f.SetCores(p.ID, hour)

	var s struct {
		VCPUs   float64 `json:"vcpus"`
		Ceiling float64 `json:"ceiling_vcpus"`
		Points  []struct {
			CPU   float64 `json:"cpu"`
			Cores float64 `json:"cores"`
		} `json:"points"`
	}
	r := call(t, f, "GET", "/v1/projects/"+p.ID+"/samples", tok, nil)
	want(t, r, 200)
	r.json(t, &s)
	if s.VCPUs != scheduler.ClassVCPUs(p.Class) || s.Ceiling != scheduler.ClassCeilingVCPUs(p.Class) {
		t.Fatalf("vcpus %v ceiling %v, want the class's %v and %v", s.VCPUs, s.Ceiling, scheduler.ClassVCPUs(p.Class), scheduler.ClassCeilingVCPUs(p.Class))
	}
	last := s.Points[len(s.Points)-1]
	if last.Cores != 5.94 || last.CPU != 1 {
		t.Fatalf("newest point %+v, want 5.94 cores and cpu clamped at 1", last)
	}
	got := getProject(t, f, tok, p.ID)
	if got.CoresUsed == nil || *got.CoresUsed != 5.94 {
		t.Fatalf("cores_used %v, want the newest point's 5.94", got.CoresUsed)
	}
}
