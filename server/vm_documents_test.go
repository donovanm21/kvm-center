package main

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"

	"kvm-center/internal/models"
)

func TestVMDocuments(t *testing.T) {
	const id = "aaaaaaaa-1111-4111-8111-111111111111"
	// hosts returns the host of every document, by document ID.
	hosts := func(d *persistData) map[string][]string {
		out := map[string][]string{}
		for _, doc := range vmDocuments(d) {
			raw, err := bson.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			id := bson.Raw(raw).Lookup("_id").StringValue()
			out[id] = append(out[id], bson.Raw(raw).Lookup("host_id").StringValue())
		}
		return out
	}
	for _, tc := range []struct {
		name string
		a, b models.VMState
		want string
	}{
		{"running on the first", models.VMRunning, models.VMPaused, "a"},
		{"running on the second", models.VMPaused, models.VMRunning, "b"},
		{"running on neither", models.VMStopped, models.VMStopped, "a"},
		{"running on both", models.VMRunning, models.VMRunning, "a"},
	} {
		got := hosts(&persistData{VMs: map[string][]*models.VM{
			"a": {{UUID: id, HostID: "a", State: tc.a}, {HostID: "a", Name: "old"}},
			"b": {{UUID: "AAAAAAAA-1111-4111-8111-111111111111", HostID: "b", State: tc.b}, {HostID: "b", Name: "old"}},
		}})
		if len(got) != 3 || len(got[id]) != 1 || got[id][0] != tc.want {
			t.Errorf("%s: %v, want the copy on %s", tc.name, got, tc.want)
		}
		if len(got["a|old"]) != 1 || len(got["b|old"]) != 1 {
			t.Errorf("%s: VMs without a UUID were merged: %v", tc.name, got)
		}
	}
	twice := &models.VM{UUID: id, HostID: "a"}
	if got := hosts(&persistData{VMs: map[string][]*models.VM{"a": {twice, twice}}}); len(got[id]) != 2 {
		t.Errorf("one host that lists a VM twice was hidden from the caller: %v", got)
	}
}
