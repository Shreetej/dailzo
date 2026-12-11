package repository

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Kinds of notification, the filters on the apps' Notifications screen.
const (
	NotifOrders    = "orders"
	NotifMoney     = "money"
	NotifCustomers = "customers"
	NotifTrdin     = "trdin"
)

// orderRef finds the order number a notification is about ("#900098").
var orderRef = regexp.MustCompile(`#([A-Za-z0-9]+)`)

// notifKind sorts a notification by what it is about. The server's phone
// notifications are plain title and body, so it reads them.
func notifKind(title, body string) string {
	t := strings.ToLower(title + " " + body)
	switch {
	case strings.Contains(t, "refund"), strings.Contains(t, "payout"):
		return NotifMoney
	case strings.Contains(t, "complaint"), strings.Contains(t, "review"):
		return NotifCustomers
	case strings.Contains(t, "appeal"), strings.Contains(t, "suspend"), strings.Contains(t, "lifted"),
		strings.Contains(t, "warning"), strings.Contains(t, "reinstated"):
		return NotifTrdin
	case strings.Contains(t, "order"), orderRef.MatchString(t):
		return NotifOrders
	}
	return NotifTrdin
}

// remember keeps a notification in the user's list, best effort: whatever
// it is about has already happened and is saved, so failing to list it
// doesn't undo that.
func remember(ctx context.Context, db queryRowDB, userID, kind, title, body string) {
	if strings.TrimSpace(userID) == "" {
		return
	}
	var orderNo *string
	if m := orderRef.FindStringSubmatch(title + " " + body); m != nil {
		orderNo = &m[1]
	}
	var id string
	err := db.QueryRow(ctx, `INSERT INTO user_notifications (id, user_id, kind, title, body, order_no)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, GetIdToRecord("NTF"), userID, kind, title, body, orderNo).Scan(&id)
	if err != nil {
		log.Printf("remember notification for %s: %v", userID, err)
	}
}

// Notification is one line on a user's Notifications screen.
type Notification struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	OrderNo   string    `json:"order_no,omitempty"`
	CreatedOn time.Time `json:"created_on"`
	Read      bool      `json:"read"`
}

// Notifications is the user's list, newest first, and how many are unread.
type Notifications struct {
	Items  []Notification `json:"items"`
	Unread int            `json:"unread"`
}

// MaxNotifications is the most one request lists.
const MaxNotifications = 100

type NotificationRepository struct {
	db *pgxpool.Pool
}

func NewNotificationRepository(db *pgxpool.Pool) *NotificationRepository {
	return &NotificationRepository{db: db}
}

// List is userID's newest notifications (limit, at most MaxNotifications),
// and their unread count.
func (r *NotificationRepository) List(ctx context.Context, userID string, limit int) (Notifications, error) {
	out := Notifications{Items: []Notification{}}
	if limit <= 0 || limit > MaxNotifications {
		limit = MaxNotifications
	}
	rows, err := r.db.Query(ctx, `SELECT id, kind, title, body, coalesce(order_no, ''), created_on, read_on IS NOT NULL
FROM user_notifications WHERE user_id = $1 ORDER BY created_on DESC, id DESC LIMIT $2`, userID, limit)
	if err != nil {
		return out, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Body, &n.OrderNo, &n.CreatedOn, &n.Read); err != nil {
			return out, fmt.Errorf("read notification: %w", err)
		}
		out.Items = append(out.Items, n)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("list notifications: %w", err)
	}
	if err := r.db.QueryRow(ctx, `SELECT count(*) FROM user_notifications WHERE user_id = $1 AND read_on IS NULL`,
		userID).Scan(&out.Unread); err != nil {
		return out, fmt.Errorf("count unread notifications: %w", err)
	}
	return out, nil
}

// MarkRead marks userID's notifications ids as read, or all of them when ids
// is empty, and returns how many changed.
func (r *NotificationRepository) MarkRead(ctx context.Context, userID string, ids []string) (int64, error) {
	q := `UPDATE user_notifications SET read_on = localtimestamp WHERE user_id = $1 AND read_on IS NULL`
	args := []any{userID}
	if len(ids) > 0 {
		q += ` AND id = ANY($2)`
		args = append(args, ids)
	}
	tag, err := r.db.Exec(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("mark notifications read: %w", err)
	}
	return tag.RowsAffected(), nil
}

// rememberForStore keeps a notification in the list of the account that
// owns orderID's store (a restaurant, or a grocery store), best effort.
func rememberForStore(ctx context.Context, db queryRowDB, orderID, kind, title, body string) {
	var owner string
	err := db.QueryRow(ctx, `SELECT coalesce(
  (SELECT created_by FROM restaurants WHERE id = o.restaurant_id),
  (SELECT user_id FROM grocery_profiles WHERE id = o.outlet_id AND o.restaurant_id IS NULL), '')
FROM orders o WHERE o.id = $1`, orderID).Scan(&owner)
	if err != nil {
		log.Printf("remember for the store of %s: %v", orderID, err)
		return
	}
	remember(ctx, db, owner, kind, title, body)
}
