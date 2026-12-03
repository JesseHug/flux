package repo

import "testing"

func TestNodeGroupOrderAndIDParsing(t *testing.T) {
	r, err := Open(t.TempDir() + "/groups.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	groups, err := r.ListNodeGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].SourceAll != 1 {
		t.Fatalf("expected seeded default SourceAll node group, got %+v", groups)
	}
	if got := ParseGroupIDs("1, 2, invalid, 0, -1, 3"); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("ParseGroupIDs = %v", got)
	}
	if got := FormatGroupIDs([]int64{3, 1, 2}); got != "3,1,2" {
		t.Fatalf("FormatGroupIDs = %q", got)
	}
}
