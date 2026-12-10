package repository

import (
	"context"
	"dailzo/models"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type OrderRepository struct {
	db *pgxpool.Pool
}

// nullIfEmpty returns nil for empty strings so optional foreign-key columns
// (restaurant_id, outlet_id, delivery_person_id) are inserted as NULL instead
// of "" — an empty string is not NULL and violates the FK constraint.
func nullIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func NewOrderRepository(db *pgxpool.Pool) *OrderRepository {
	return &OrderRepository{db: db}
}

// CreateOrder inserts a new order into the database
func (r *OrderRepository) CreateOrder(ctx context.Context, order models.Order) (string, error) {

	id := GetIdToRecord("ORDR") // Assuming you have a function to generate IDs
	query := `INSERT INTO orders 
		(id, user_id, restaurant_id, status, total_amount, order_date, delivery_person_id, created_on, last_updated_on, created_by, last_modified_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING id`

	// Execute the query and return the generated id
	err := r.db.QueryRow(ctx, query,
		id,
		order.UserID,
		nullIfEmpty(order.RestaurantID),
		order.Status,
		order.TotalAmount,
		time.Now(),
		nullIfEmpty(order.DeliveryPersonID),
		time.Now(),
		time.Now(),
		nullIfEmpty(LoggedInUserID(ctx)),
		nullIfEmpty(LoggedInUserID(ctx)),
	).Scan(&order.ID)

	if err != nil {
		return "", err
	}

	return id, nil
}

// GetOrderByID retrieves an order by its ID
func (r *OrderRepository) GetOrderByID(ctx context.Context, id string) (*models.Order, error) {
	query := `SELECT id, user_id, COALESCE(restaurant_id, ''), status, total_amount, order_date, COALESCE(delivery_person_id, ''), created_on, last_updated_on, COALESCE(created_by, ''), COALESCE(last_modified_by, '')
		FROM orders
		WHERE id = $1`

	var order models.Order
	err := r.db.QueryRow(ctx, query, id).Scan(
		&order.ID,
		&order.UserID,
		&order.RestaurantID,
		&order.Status,
		&order.TotalAmount,
		&order.OrderDate,
		&order.DeliveryPersonID,
		&order.CreatedOn,
		&order.LastUpdatedOn,
		&order.CreatedBy,
		&order.LastModifiedBy,
	)

	if err != nil {
		println("Error in query:", err.Error())
		return nil, err
	}

	return &order, nil
}

// GetOrderByID retrieves an order by its ID
func (r *OrderRepository) GetOrders(ctx context.Context) ([]models.Order, error) {
	query := `SELECT id, user_id, COALESCE(restaurant_id, ''), status, total_amount, order_date, COALESCE(delivery_person_id, ''), created_on, last_updated_on, COALESCE(created_by, ''), COALESCE(last_modified_by, '')
		FROM orders`

	rows, err := r.db.Query(ctx, query)
	var orders []models.Order

	if err == pgx.ErrNoRows {
		return nil, errors.New("no orders found")
	}
	defer rows.Close()
	for rows.Next() {
		var order models.Order
		if err := rows.Scan(
			&order.ID,
			&order.UserID,
			&order.RestaurantID,
			&order.Status,
			&order.TotalAmount,
			&order.OrderDate,
			&order.DeliveryPersonID,
			&order.CreatedOn,
			&order.LastUpdatedOn,
			&order.CreatedBy,
			&order.LastModifiedBy,
		); err != nil {
			return nil, err
		}

		orders = append(orders, order)
	}

	if err != nil {
		println("Error in query:", err.Error())
		return nil, err
	}

	return orders, nil
}

// UpdateOrder updates an existing order in the database
// func (r *OrderRepository) UpdateOrder(ctx context.Context, order models.Order) error {
// 	query := `UPDATE orders
// 		SET user_id = $1, restaurant_id = $2, status = $3, total_amount = $4,  delivery_person_id = $5, last_updated_on = $6, last_modified_by = $7
// 		WHERE id = $8`

// 	_, err := r.db.Exec(ctx, query,
// 		order.UserID,
// 		order.RestaurantID,
// 		order.Status,
// 		order.TotalAmount,
// 		order.DeliveryPersonID,
// 		time.Now(),
// 		LoggedInUserID(ctx),
// 		order.ID,
// 	)
// 	println("Error in query:", err.Error())
// 	if err != nil {
// 		println("Error in query:", err.Error())
// 		return err
// 	}

// 	return nil
// }

func (r *OrderRepository) UpdateOrder(ctx context.Context, order models.Order) error {
	// Validate that the required fields are provided
	if order.ID == "" {
		return fmt.Errorf("order ID cannot be empty")
	}
	if order.Status == "" {
		return fmt.Errorf("order status cannot be empty")
	}

	// Define the SQL update query
	query := `UPDATE orders 
		SET user_id = $1, restaurant_id = $2, status = $3, total_amount = $4, 
			delivery_person_id = $5, last_updated_on = $6, last_modified_by = $7
		WHERE id = $8`

	// Execute the update query
	result, err := r.db.Exec(ctx, query,
		order.UserID,
		order.RestaurantID,
		order.Status,
		order.TotalAmount,
		order.DeliveryPersonID,
		time.Now(),
		LoggedInUserID(ctx),
		order.ID,
	)

	// Check for errors in the query execution
	if err != nil {
		// Log the error for debugging
		println("Error executing query:", err.Error())
		return fmt.Errorf("failed to update order: %w", err)
	}

	// Check if any rows were affected by the update
	rowsAffected := result.RowsAffected()
	if rowsAffected == 0 {
		// If no rows were affected, it means the order with the provided ID was not found
		return fmt.Errorf("no order found with ID %s", order.ID)
	}

	// Successful update
	return nil
}

// DeleteOrder deletes an order by its ID
func (r *OrderRepository) DeleteOrder(ctx context.Context, id string) error {
	query := `DELETE FROM orders WHERE id = $1`

	_, err := r.db.Exec(ctx, query, id)

	if err != nil {
		println("Error in query:", err.Error())
		return err
	}

	return nil
}

// GetOrdersWithFilters retrieves orders with optional status and outlet filters
func (r *OrderRepository) GetOrdersWithFilters(ctx context.Context, status *string, outletID *string) ([]models.Order, error) {
	query := `SELECT id, user_id, restaurant_id, outlet_id, status, delivery_status,
		total_amount, order_date,
		delivery_person_id, created_on, last_updated_on, created_by, last_modified_by
		FROM orders WHERE 1=1`

	args := []interface{}{}
	argCount := 0

	if status != nil && *status != "" {
		argCount++
		query += fmt.Sprintf(" AND status = $%d", argCount)
		args = append(args, *status)
	}

	if outletID != nil && *outletID != "" {
		argCount++
		// Single shared placeholder: match either the restaurant or outlet id.
		query += fmt.Sprintf(" AND (restaurant_id = $%d OR outlet_id = $%d)", argCount, argCount)
		args = append(args, *outletID)
	}

	query += " ORDER BY order_date DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query orders: %w", err)
	}
	defer rows.Close()

	var orders []models.Order
	for rows.Next() {
		var order models.Order
		if err := rows.Scan(
			&order.ID,
			&order.UserID,
			&order.RestaurantID,
			&order.OutletID,
			&order.Status,
			&order.DeliveryStatus,
			&order.TotalAmount,
			&order.OrderDate,
			&order.DeliveryPersonID,
			&order.CreatedOn,
			&order.LastUpdatedOn,
			&order.CreatedBy,
			&order.LastModifiedBy,
		); err != nil {
			return nil, fmt.Errorf("failed to scan order: %w", err)
		}
		orders = append(orders, order)
	}

	return orders, nil
}

// UpdateOrderStatus updates only the status of an order
// UpdateOrderStatus moves an order to status, only if it is still at from
// when from is set (ErrStatusChanged otherwise).
func (r *OrderRepository) UpdateOrderStatus(ctx context.Context, orderID, from, status string) error {
	// Also move what the customer sees (delivery_status), as the vendor route
	// does; this route used to leave it unchanged.
	query := `UPDATE orders
		SET status = $1, last_updated_on = $2, last_modified_by = $3,
		    delivery_status = COALESCE(NULLIF($5, ''), delivery_status),
		    accepted_at = CASE WHEN $1 IN ('confirmed', 'preparing', 'ready') THEN COALESCE(accepted_at, NOW())
		                  ELSE accepted_at END
		WHERE id = $4 AND ($6 = '' OR lower(coalesce(status, '')) = $6)`

	result, err := r.db.Exec(ctx, query,
		status,
		time.Now(),
		LoggedInUserID(ctx),
		orderID,
		deliveryStatusFor(status),
		strings.ToLower(from),
	)

	if err != nil {
		return fmt.Errorf("failed to update order status: %w", err)
	}

	if result.RowsAffected() == 0 {
		if from != "" {
			return ErrStatusChanged
		}
		return errors.New("order not found")
	}

	return nil
}

// AssignDeliveryPerson assigns a delivery person to an order
func (r *OrderRepository) AssignDeliveryPerson(ctx context.Context, orderID string, deliveryPersonID string) error {
	// Only a ready order no rider has yet: this used to take any order, even
	// one another rider was carrying.
	query := `UPDATE orders
		SET delivery_person_id = $1, delivery_status = 'assigned', rider_assigned_on = localtimestamp,
			last_updated_on = $2, last_modified_by = $3
		WHERE id = $4 AND status = 'ready' AND delivery_person_id IS NULL`

	now := time.Now()
	result, err := r.db.Exec(ctx, query,
		deliveryPersonID,
		now,
		LoggedInUserID(ctx),
		orderID,
	)

	if err != nil {
		return fmt.Errorf("failed to assign delivery person: %w", err)
	}

	if result.RowsAffected() == 0 {
		var exists bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE id = $1)`, orderID).Scan(&exists); err != nil {
			return fmt.Errorf("failed to assign delivery person: %w", err)
		}
		if exists {
			return ErrStatusChanged
		}
		return errors.New("order not found")
	}

	// Create a delivery_tasks row (idempotent) so the partner's active-task
	// query surfaces this order, and log an initial trace event.
	var restaurantName, deliveryAddress string
	_ = r.db.QueryRow(ctx,
		`SELECT COALESCE(restaurant_name,''), COALESCE(delivery_address,'') FROM orders WHERE id=$1`, orderID).
		Scan(&restaurantName, &deliveryAddress)
	taskID := GetIdToRecord("DTSK")
	if _, err := r.db.Exec(ctx, `
		INSERT INTO delivery_tasks (id, order_id, delivery_person_id, status, eta_mins,
			pickup_point, drop_point, assigned_at, created_on, last_updated_on)
		SELECT $1,$2,$3,'assigned',$4,$5,$6,$7,$7,$7
		WHERE NOT EXISTS (
			SELECT 1 FROM delivery_tasks WHERE order_id=$2 AND status NOT IN ('delivered','cancelled'))`,
		taskID, orderID, deliveryPersonID, 25, restaurantName, deliveryAddress, now); err == nil {
		_, _ = r.db.Exec(ctx, `
			INSERT INTO delivery_trace_events (id, order_id, delivery_task_id, status, actor_type, notes)
			VALUES ($1,$2,$3,'assigned','system','Delivery partner assigned')`,
			GetIdToRecord("DTRC"), orderID, taskID)
	}

	return nil
}
