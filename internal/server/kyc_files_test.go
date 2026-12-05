package server

import (
	"maps"
	"testing"
)

// Both ways a rider's documents are kept give the fleet a link per document.
func TestKYCFiles(t *testing.T) {
	old := `{"Driving licence": "kyc/U1/a.jpg", "empty": ""}`
	if got, want := kycFiles(old, "en"), map[string]string{"Driving licence": "kyc/U1/a.jpg"}; !maps.Equal(got, want) {
		t.Errorf("older rider: %v", got)
	}
	joined := `{"istimara": {"file": "kyc/U2/i.png", "expiry": "2027-06-30"},
		"owner_id": {"file": "kyc/U2/o.pdf", "number": "1012345672"},
		"driving_licence": {"number": "1098765432"}}`
	got := kycFiles(joined, "en")
	if len(got) != 2 || got["ID or Iqama"] != "kyc/U2/o.pdf" {
		t.Errorf("joined rider: %v", got)
	}
	ar := kycFiles(joined, "ar")
	if len(ar) != 2 || ar["رخصة سير المركبة (الاستمارة)"] != "kyc/U2/i.png" || ar["الهوية أو الإقامة"] != "kyc/U2/o.pdf" {
		t.Errorf("joined rider, Arabic: %v", ar)
	}
	if kycFiles(`not json`, "en") != nil {
		t.Error("bad json")
	}
}
