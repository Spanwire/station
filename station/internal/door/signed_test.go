package door

import "testing"

// The code requirement names Spanwire's Team ID and the app's identifier, anchored at Apple; without either it is
// refused, so the door lets nobody in.
func TestSigned_Requirement(t *testing.T) {
	req, err := Signed{TeamID: "ABCDE12345", AppID: "app.spanwire.mac"}.requirement()
	want := `anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345" and identifier "app.spanwire.mac"`
	if err != nil || req != want {
		t.Fatalf("%q, %v", req, err)
	}
	incomplete := []Signed{
		{},
		{TeamID: "ABCDE12345"},
		{AppID: "app.spanwire.mac"},
	}
	for _, s := range incomplete {
		if _, err := s.requirement(); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
	if BuiltIn() != (Signed{TeamID: TeamID, AppID: AppID}) {
		t.Fatal("BuiltIn is not the linked-in IDs")
	}
}
