package repository

import (
	"context"
	"testing"
)

// A rider's documents are the ones their country asks riders for, named in
// their language, marked from the files they really uploaded.
func TestRiderDocuments(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewDeliveryRepository(pool)
	user, rider := GetIdToRecord("DCUSR"), GetIdToRecord("DCRDR")
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = $1`, rider)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, user)
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, user)
	// Licence and ID uploaded, the vehicle registration not yet.
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, city, vehicle_type, vehicle_number, license_number, country, kyc_status, kyc_documents)
		VALUES ($1, $2, 'Doc Rider', '1', 'riyadh', 'motorbike', 'ABC 1234', '1089012346', 'SA', 'pending',
		'{"driving_licence":{"file":"kyc/l.jpg"},"owner_id":{"file":"kyc/i.jpg"}}')`, rider, user)

	check := func(lang string, want [][2]string) {
		t.Helper()
		docs, err := repo.GetDocuments(ctx, user, lang)
		if err != nil {
			t.Fatal(err)
		}
		if len(docs) != len(want) {
			t.Fatalf("%s: %d documents %+v, want %d", lang, len(docs), docs, len(want))
		}
		for i, w := range want {
			if docs[i].Name != w[0] || docs[i].Status != w[1] {
				t.Errorf("%s doc %d: %s %s, want %s %s", lang, i, docs[i].Name, docs[i].Status, w[0], w[1])
			}
		}
	}
	check("en", [][2]string{
		{"Vehicle registration (Istimara)", "missing"},
		{"Driving licence", "uploaded"},
		{"ID or Iqama", "uploaded"},
	})
	exec(`UPDATE delivery_profiles SET kyc_status = 'verified' WHERE id = $1`, rider)
	check("ar", [][2]string{
		{"رخصة سير المركبة (الاستمارة)", "missing"},
		{"رخصة القيادة", "verified"},
		{"الهوية أو الإقامة", "verified"},
	})
}
