package repository

import (
	"context"
	"testing"
)

// An approval whose fleet was deleted isn't listed, counted or approvable.
func TestOrphanApprovalHidden(t *testing.T) {
	pool := testDB(t)
	repo := NewAdminRepository(pool)
	ctx := context.Background()
	id := GetIdToRecord("APRVTEST")
	if _, err := pool.Exec(ctx, `INSERT INTO approvals (id, entity_type, entity_id, status, submitted_at)
		VALUES ($1, 'delivery_vendor', 'FLTV-NO-SUCH-FLEET', 'pending', localtimestamp)`, id); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM approvals WHERE id = $1`, id); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	list, err := repo.GetApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.ID == id {
			t.Error("an approval for a deleted fleet is listed")
		}
	}
	var counted bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM approvals a WHERE a.id = $1 AND `+approvalLive+`)`, id).Scan(&counted); err != nil || counted {
		t.Errorf("counted as waiting: %v %v", counted, err)
	}
	if err := repo.Approve(ctx, id, "", "ADMIN"); err == nil {
		t.Error("approved a deleted fleet")
	}
}
