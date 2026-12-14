package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Grocery stores count their stock (the partner app asks for it on every
// item); restaurants don't, so a dish is never refused for its stock, only
// when the store turns it off.

// OutOfStockError is returned when a grocery item has fewer left than asked.
type OutOfStockError struct {
	Item string // the item's name
	Left int    // how many are left (0 = sold out)
}

func (e *OutOfStockError) Error() string {
	if e.Left <= 0 {
		return e.Item + " is out of stock"
	}
	return fmt.Sprintf("only %d of %s left", e.Left, e.Item)
}

// checkStock refuses want of a grocery item when fewer are left. Other
// products, and ones that aren't found, pass.
func checkStock(ctx context.Context, q rowQuerier, productID string, want int) error {
	var name, kind string
	var left int
	err := q.QueryRow(ctx, `SELECT name, coalesce(kind, ''), coalesce(stock_quantity, 0)
FROM food_products WHERE trim(id) = trim($1)`, productID).Scan(&name, &kind, &left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read stock: %w", err)
	}
	if kind == "grocery" && want > left {
		return &OutOfStockError{Item: name, Left: max(left, 0)}
	}
	return nil
}

// inCartQty is how many of a product the user already has in the cart,
// over every size and choice, leaving out line skip.
func inCartQty(ctx context.Context, q rowQuerier, userID, productID, skip string) (int, error) {
	var n int
	if err := q.QueryRow(ctx, `SELECT coalesce(sum(quantity), 0)::int FROM cart_items
WHERE user_id = $1 AND trim(product_id) = trim($2) AND id <> $3`, userID, productID, skip).Scan(&n); err != nil {
		return 0, fmt.Errorf("read cart: %w", err)
	}
	return n, nil
}

// takeStock checks the order's grocery items are still there and takes them
// off the stock, holding the rows until the order is saved so two customers
// can't buy the last one.
func takeStock(ctx context.Context, tx pgx.Tx, cart []map[string]any) error {
	want := map[string]int{}
	order := []string{}
	for _, line := range cart {
		pid := strings.TrimSpace(strVal(line["product_id"]))
		if _, seen := want[pid]; !seen {
			order = append(order, pid)
		}
		want[pid] += toInt(line["quantity"])
	}
	for _, pid := range order {
		var name, kind string
		var left int
		err := tx.QueryRow(ctx, `SELECT name, coalesce(kind, ''), coalesce(stock_quantity, 0)
FROM food_products WHERE id = $1 FOR UPDATE`, pid).Scan(&name, &kind, &left)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read stock of %s: %w", pid, err)
		}
		if kind != "grocery" {
			continue
		}
		if want[pid] > left {
			return &OutOfStockError{Item: name, Left: max(left, 0)}
		}
		if _, err := tx.Exec(ctx, `UPDATE food_products SET stock_quantity = stock_quantity - $2 WHERE id = $1`,
			pid, want[pid]); err != nil {
			return fmt.Errorf("update stock of %s: %w", pid, err)
		}
	}
	return nil
}

// returnStock puts a cancelled order's grocery items back on the shelf,
// except the ones the store said had run out.
func returnStock(ctx context.Context, tx pgx.Tx, orderID string) error {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT coalesce(items, '[]'::jsonb) FROM orders WHERE id = $1`, orderID).Scan(&raw); err != nil {
		return fmt.Errorf("return stock: %w", err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("return stock: %w", err)
	}
	for _, it := range items {
		pid := strings.TrimSpace(strVal(it["product_id"]))
		qty := toInt(it["quantity"])
		if pid == "" || qty <= 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE food_products SET stock_quantity = coalesce(stock_quantity, 0) + $2
WHERE trim(id) = $1 AND kind = 'grocery'
  AND NOT EXISTS (SELECT 1 FROM order_out_of_stock_items o WHERE o.order_id = $3 AND trim(o.product_id) = $1)`,
			pid, qty, orderID); err != nil {
			return fmt.Errorf("return stock of %s: %w", pid, err)
		}
	}
	return nil
}

// soldOut marks grocery items the store said ran out as having none left.
func soldOut(ctx context.Context, tx pgx.Tx, productIDs []string) error {
	if _, err := tx.Exec(ctx, `UPDATE food_products SET stock_quantity = 0
WHERE trim(id) = ANY($1) AND kind = 'grocery'`, productIDs); err != nil {
		return fmt.Errorf("mark sold out: %w", err)
	}
	return nil
}
