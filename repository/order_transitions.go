package repository

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Why an order status change is refused.
var (
	// ErrStatusNotYours: the caller has no part in this step (403).
	ErrStatusNotYours = errors.New("you can't change this order's status")
	// ErrStatusOutOfOrder: the step can't follow the order's current one,
	// or the order is already delivered or cancelled (409).
	ErrStatusOutOfOrder = errors.New("this order can't move to that step from where it is now")
	// ErrStatusChanged: someone else changed the order first (409).
	ErrStatusChanged = errors.New("this order was just changed by someone else; refresh and try again")
)

// statusRank is how far along an order is. Cancelled is outside the line.
var statusRank = map[string]int{
	"pending": 0, "confirmed": 1, "preparing": 2, "ready": 3,
	"picked_up": 4, "in_transit": 5, "out_for_delivery": 5, "delivered": 6,
}

// ReadyRank is the rank of "ready", the last step the store takes alone.
var ReadyRank = statusRank["ready"]

// StatusRank is how far along an order status is (see statusRank).
func StatusRank(status string) (int, bool) {
	r, ok := statusRank[strings.ToLower(status)]
	return r, ok
}

// CheckStatusChange decides whether a caller may move an order from one
// status to another:
//   - nothing moves once an order is delivered or cancelled;
//   - the store that sells it moves it forward through confirmed, preparing
//     and ready, hands it to the rider (picked_up) once ready, and may cancel
//     it until it is picked up;
//   - its rider picks it up once the store is making it or has it ready, then
//     takes it on its way and delivers it; never backwards;
//   - admin may make any change except out of delivered or cancelled.
//
// Setting the status it already has is not a change and is left to the
// caller to answer as done.
func CheckStatusChange(from, to string, seller, rider bool, userType string) error {
	from, to = strings.ToLower(from), strings.ToLower(to)
	if !seller && !rider && userType != "admin" {
		return ErrStatusNotYours
	}
	if from == "delivered" || from == "cancelled" {
		return ErrStatusOutOfOrder
	}
	fr, okFrom := statusRank[from]
	tr, okTo := statusRank[to]
	if userType == "admin" {
		if to == "cancelled" || okTo {
			return nil
		}
		return ErrStatusOutOfOrder
	}
	if !okFrom {
		// An unknown current status (old data): only cancelling is safe.
		fr = 0
	}
	if seller {
		switch {
		case to == "cancelled" && fr <= statusRank["ready"]:
			return nil
		case (to == "confirmed" || to == "preparing" || to == "ready") && tr > fr:
			return nil
		case to == "picked_up" && from == "ready":
			return nil
		}
	}
	if rider {
		switch to {
		case "picked_up":
			if from == "preparing" || from == "ready" {
				return nil
			}
		case "in_transit", "out_for_delivery":
			if fr >= statusRank["picked_up"] && tr >= fr {
				return nil
			}
		case "delivered":
			if fr >= statusRank["picked_up"] {
				return nil
			}
		}
	}
	if (seller && sellerSteps[to]) || (rider && riderSteps[to]) {
		return ErrStatusOutOfOrder
	}
	return ErrStatusNotYours
}

// The steps each side ever sets; anything else isn't theirs to set.
var (
	sellerSteps = map[string]bool{"confirmed": true, "preparing": true, "ready": true, "picked_up": true, "cancelled": true}
	riderSteps  = map[string]bool{"picked_up": true, "in_transit": true, "out_for_delivery": true, "delivered": true}
)

// OrderSteps is what a status change is checked against.
type OrderSteps struct {
	Status, PickupOTP, DeliveryOTP string
	// HasRider: a rider has taken the order.
	HasRider bool
	// WaitingForCustomer: the store said items ran out and the customer
	// hasn't answered yet (go on without them, or cancel).
	WaitingForCustomer bool
}

// ErrWaitingForCustomer: the order can't move on while the customer is
// deciding about items that ran out; their answer could still cancel it.
var ErrWaitingForCustomer = errors.New("the customer hasn't answered about the items that ran out yet")

// WaitBlocks reports whether moving to status must wait for the
// customer's answer: every step from ready on does.
func (s OrderSteps) WaitBlocks(status string) bool {
	r, ok := statusRank[strings.ToLower(status)]
	return s.WaitingForCustomer && ok && r >= statusRank["ready"]
}

// MaxCodeTries is how many wrong codes a rider may type for one step.
const MaxCodeTries = 5

// ErrCodeLocked: too many wrong codes; Trdin support finishes the step.
var ErrCodeLocked = errors.New("too many wrong codes for this order; call Trdin support to finish it")

func orderSteps(ctx context.Context, db *pgxpool.Pool, orderID string) (OrderSteps, error) {
	var s OrderSteps
	err := db.QueryRow(ctx, `SELECT lower(coalesce(status, '')), coalesce(pickup_otp, ''), coalesce(delivery_otp, ''),
		coalesce(delivery_person_id, '') <> '', stock_asked_on IS NOT NULL AND coalesce(stock_answer, '') = ''
		FROM orders WHERE trim(id) = trim($1)`, orderID).Scan(&s.Status, &s.PickupOTP, &s.DeliveryOTP, &s.HasRider,
		&s.WaitingForCustomer)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrOrderNotFound
	}
	if err != nil {
		return s, fmt.Errorf("read order %s: %w", orderID, err)
	}
	return s, nil
}

// OrderSteps reads the order's status and its pickup and delivery codes.
func (r *StorefrontRepository) OrderSteps(ctx context.Context, orderID string) (OrderSteps, error) {
	return orderSteps(ctx, r.db, orderID)
}

// OrderSteps is StorefrontRepository.OrderSteps for the generated routes.
func (r *OrderRepository) OrderSteps(ctx context.Context, orderID string) (OrderSteps, error) {
	return orderSteps(ctx, r.db, orderID)
}

// CodeMatches compares a code the rider typed with the order's own, ignoring
// spaces. An order without a code can't be matched.
func CodeMatches(want, got string) bool {
	want, got = strings.TrimSpace(want), strings.TrimSpace(got)
	return want != "" && want == got
}

// pickupBuckets are Trdin's own Firebase Storage buckets (project dailzo).
var pickupBuckets = map[string]bool{"dailzo.firebasestorage.app": true, "dailzo.appspot.com": true}

// IsPickupPhotoFor reports whether raw is a handover photo the partner app
// took for this order: a file under delivery_pickups/<orderID>/ in Trdin's
// own bucket. A photo from another order, or from anywhere else, isn't.
func IsPickupPhotoFor(raw, orderID string) bool {
	orderID = strings.TrimSpace(orderID)
	if orderID == "" || strings.ContainsAny(orderID, "/\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "firebasestorage.googleapis.com" || u.User != nil {
		return false
	}
	// /v0/b/<bucket>/o/<object, escaped>
	parts := strings.SplitN(strings.TrimPrefix(u.EscapedPath(), "/"), "/", 5)
	if len(parts) != 5 || parts[0] != "v0" || parts[1] != "b" || !pickupBuckets[parts[2]] || parts[3] != "o" {
		return false
	}
	object, err := url.PathUnescape(parts[4])
	if err != nil {
		return false
	}
	rest, ok := strings.CutPrefix(object, "delivery_pickups/"+orderID+"/")
	return ok && rest != "" && !strings.Contains(rest, "/") && !strings.Contains(rest, "..")
}

// RiderArrivedAtStore reports whether this rider said they're at the store
// for this order.
func (r *StorefrontRepository) RiderArrivedAtStore(ctx context.Context, orderID, riderID string) (bool, error) {
	var ok bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_trace_events
		WHERE order_id = $1 AND status = $2 AND actor_id = $3)`, orderID, StoreArrivalStatus, riderID).Scan(&ok); err != nil {
		return false, fmt.Errorf("read store arrival: %w", err)
	}
	return ok, nil
}

// RecordPickupPhoto keeps the rider's handover photo on the order's history
// for Trdin to check.
func (r *StorefrontRepository) RecordPickupPhoto(ctx context.Context, orderID, riderID, url string) error {
	_, err := r.db.Exec(ctx, `INSERT INTO delivery_trace_events (id, order_id, status, actor_type, actor_id, notes)
		VALUES ($1, $2, 'pickup_photo', 'delivery_partner', $3, $4)`, GetIdToRecord("DTRC"), orderID, riderID, url)
	if err != nil {
		return fmt.Errorf("record pickup photo: %w", err)
	}
	return nil
}

// MaxTip is the largest tip a customer can add to one order.
const MaxTip = 500

// ErrBadTip: a tip below zero or above MaxTip.
var ErrBadTip = fmt.Errorf("a tip must be between 0 and %d", MaxTip)

// randomCode is a 4-digit order code from crypto/rand.
func randomCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return "", fmt.Errorf("make order code: %w", err)
	}
	return fmt.Sprintf("%04d", n.Int64()), nil
}

// ClaimCodeTry takes one of the order's tries for a pickup or delivery
// code before the code is compared, so parallel guesses can't get past
// MaxCodeTries. ok is false once they are used up. A right code gives the
// try back with ReturnCodeTry.
func (r *StorefrontRepository) ClaimCodeTry(ctx context.Context, orderID string, delivery bool) (bool, error) {
	col := codeTriesColumn(delivery)
	tag, err := r.db.Exec(ctx, `UPDATE orders SET `+col+` = `+col+` + 1 WHERE id = $1 AND `+col+` < $2`,
		orderID, MaxCodeTries)
	if err != nil {
		return false, fmt.Errorf("claim code try: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReturnCodeTry gives back a try that was claimed for a right code.
func (r *StorefrontRepository) ReturnCodeTry(ctx context.Context, orderID string, delivery bool) error {
	col := codeTriesColumn(delivery)
	if _, err := r.db.Exec(ctx, `UPDATE orders SET `+col+` = greatest(`+col+` - 1, 0) WHERE id = $1`, orderID); err != nil {
		return fmt.Errorf("return code try: %w", err)
	}
	return nil
}

func codeTriesColumn(delivery bool) string {
	if delivery {
		return "delivery_code_tries"
	}
	return "pickup_code_tries"
}

// orderParts reports whether the order exists and whether userID is its
// customer, the store that sells it, or its rider.
func orderParts(ctx context.Context, db *pgxpool.Pool, orderID, userID string) (found, customer, seller, rider bool, err error) {
	found, seller, rider, err = orderActor(ctx, db, orderID, userID)
	if err != nil || !found {
		return found, false, false, false, err
	}
	if err = db.QueryRow(ctx, `SELECT trim(coalesce(user_id, '')) = trim($2) AND $2 <> '' FROM orders WHERE trim(id) = trim($1)`,
		orderID, userID).Scan(&customer); err != nil {
		return found, false, false, false, fmt.Errorf("order customer: %w", err)
	}
	return found, customer, seller, rider, nil
}

// OrderParts is orderParts for the generated routes.
func (r *OrderRepository) OrderParts(ctx context.Context, orderID, userID string) (found, customer, seller, rider bool, err error) {
	return orderParts(ctx, r.db, orderID, userID)
}
