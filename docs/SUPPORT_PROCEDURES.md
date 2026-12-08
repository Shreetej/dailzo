# Trdin procedures: what the code enforces today

Snapshot as of 2026-12-08, including the uncommitted backend changes for cancelling, refunds, store hours, rider limits and weekly payouts (migrations/056_order_gap_fixes.sql). It is drawn only from the code, for two uses: writing Trdin Assist help topics and planning end-to-end tests.

Times are wall clock in the market (Asia/Riyadh).

**Where the references point**
- `BE:` = `/Users/shree/projects/pers/dailzo` (backend)
- `VA:` = `/Users/shree/projects/pers/dailzo_vendor/lib` (partner app)
- `CA:` = `/Users/shree/projects/pers/dailzocustomerapp/lib` (customer app)
- References with no prefix are in BE.

"Not enforced in code" means no server code checks or does it. It may still exist as text in an app.

---

## 1. Order lifecycle

### 1.1 Statuses

**Order statuses**
- The list accepted by the status routes is: `pending`, `confirmed`, `preparing`, `ready`, `picked_up`, `in_transit`, `delivered`, `cancelled` (models/order_status.go:7-16).
- `out_for_delivery` has a rank (repository/order_transitions.go:28-31) but is **not** in that list, so no route can set it.

**Customer-facing `delivery_status`**
- Starts at `placed` (repository/storefront_repository.go:1080).
- It mirrors the order status (:1084-1100):

| Order status | `delivery_status` shown |
|---|---|
| confirmed, preparing | preparing |
| ready | ready |
| picked_up, in_transit | out_for_delivery |
| delivered | delivered |
| cancelled | cancelled |

**Order history**
- Every status change is written to `delivery_trace_events` by a database trigger (migrations/046_trdin_control.sql:84-99).
- Trdin, fleet and store steps add their own rows (repository/order_control_repository.go:497-504).

### 1.2 Who may move an order (`CheckStatusChange`, repository/order_transitions.go:45-95)

| Actor | Allowed moves | Ref |
|---|---|---|
| Nobody | Out of `delivered` or `cancelled` | :50-52 |
| **Customer** | **None on the status routes.** A customer is not seller, rider or admin, so the answer is 403. The customer cancels or asks Trdin to cancel through their own routes (§2). | :47-49 |
| Store (seller) | Forward only to `confirmed`, `preparing` or `ready` (it may skip steps). `ready` → `picked_up` only once a rider has the order. Cancel while the order is at or before `ready`. | :65-74; controllers/storefront_controller.go:406-408 |
| Rider (order's `delivery_person_id`) | `preparing` or `ready` → `picked_up`; then `in_transit`; then `delivered` from `picked_up` onward. Never backwards. | :75-90 |
| Admin | Any status in the list, including `cancelled`, except out of `delivered` or `cancelled`. No code checks. | :55-60 |

**What the rider must prove** (`PATCH /vendor/orders/:id/status`, controllers/storefront_controller.go:347-485)
- **Pick-up:**
  - the store's 4-digit pickup code, or
  - a photo stored under `delivery_pickups/<orderID>/` in Trdin's bucket, which is allowed only after the rider tapped "arrived at store" (:410-427, :711-733; repository/order_transitions.go:153-173).
- **Delivery:** the customer's 4-digit delivery code (:428-433).
- Both codes come from crypto/rand when the order is placed (repository/storefront_repository.go:734-741; order_transitions.go:204-210).

**Code tries and visibility**
- Each code allows `MaxCodeTries = 5` wrong attempts. After that the answer is 429 `CODE_LOCKED`: "call Trdin support to finish it" (order_transitions.go:110-114; storefront_controller.go:490-511).
- Only admin can then finish the step, with a status change that needs no code.
- The customer sees only the delivery code and the store only the pickup code; the rider sees neither (storefront_controller.go:279-307).

**Accepting and preparation time**
- "Accepting" means moving the order to `preparing`. That stamps `accepted_at` and the preparation time, 0-180 minutes, where 0 keeps the old value (`MaxPrepMinutes`, storefront_repository.go:1106-1124; storefront_controller.go:479-483).
- A store that moves `pending` → `confirmed` does **not** stamp `accepted_at`. Auto-cancel still skips the order, because that rule only looks at `pending` orders. For the customer, though, `confirmed` already counts as accepted: they can no longer cancel themselves (§2).

**Store cancelling on the status route**
- On `PATCH /vendor/orders/:id/status`, a store (not admin) moving its order to `cancelled` goes through the store-cancel step in §2 (storefront_controller.go:453-466).
- On the generated `PATCH /orders/{id}/status`, and for admin on either route, `cancelled` is a plain status change: no reason, no refund, no notifications, the delivery task stays open and the cash payment stays `cod_pending` (internal/server/order_handlers.go:33-88; storefront_repository.go:1129-1170). See §11.

**Generated route `PATCH /orders/{id}/status`**
- Uses the same rules, but riders are refused there (internal/server/order_handlers.go:64-66).
- It does **not** have the `NO_RIDER_YET` check.

### 1.3 Placing an order (`POST /orders` → `Checkout`, repository/storefront_repository.go:509-825)

**What checkout refuses**

| Check | Answer | Ref |
|---|---|---|
| Delivery address string is blank | 400 `DELIVERY_ADDRESS_REQUIRED` | :513-515 |
| Cart is empty | 400 | :580-582 |
| Cart has more than one restaurant | 409 `CART_MANY_RESTAURANTS` | :583-585 |
| A dish is outside its dish times | 409 `DISH_NOT_AVAILABLE` | :586-592 |
| A store has a live Trdin `stop_orders` or `suspend` action | 409 `STORE_NOT_TAKING_ORDERS` | :679-686; partner_actions_repository.go:796-808 |
| A store is closed: its owner switched it off in the partner app, or it is outside its opening hours | 409 `STORE_CLOSED`, with details `store` (its name), `closed_reason` (`switched_off` or `hours`) and, for hours, `opens_at` (HH:MM) | :687-694; controllers/storefront_controller.go:735-740 |
| Tip is below 0 or above `MaxTip` = 500 | 400 `BAD_TIP` | :696-699; order_transitions.go:198 |
| Coupon doesn't apply | 400 `COUPON_NOT_APPLICABLE` | :708-715 |

**Store open or closed** (repository/store_hours.go)
- A store is closed when the owner's switch in the partner app is off (`vendor_store_status`, one switch per owner account, so it covers all of that owner's stores), or the time is outside its hours (:16-26, 55-64, 69-78).
- Hours are restaurant `opening_time`–`closing_time`, or grocery `working_hours` "HH:MM-HH:MM". Closing before opening runs past midnight (18:00–02:00). No hours, unreadable hours or equal times count as open (:41-53).
- The time is the market's wall clock (Asia/Riyadh) (:93).
- The same check refuses **add to cart** with 409 `STORE_CLOSED` (storefront_repository.go:390-403).
- The restaurant list shows `is_open`, `closed_reason`, `opens_at` and lists open stores first (:203-212; store_hours.go:116-132). Product rows carry `store_open`, `store_closed_reason` and `store_opens_at` (storefront_repository.go:121-137).

**What checkout allows**
- Food and grocery may be mixed in one cart (`cart_type` `mixed`, :524).

**Pricing**
- Prices, fees and VAT are computed on the server. The client's `delivery_fee`, `tax_amount` and `discount` are ignored (:668-719).

**Trdin credit at checkout**
- With `use_credit: true`, the customer's Trdin credit is used first, up to the order total (:785-792; repository/refund_flow.go:462-485).
- The reply carries `credit_used` and `to_pay` (storefront_repository.go:823). The rider collects only `to_pay` (§5.2).
- Credit is only used when the app asks for it.

**Not enforced in code at checkout**
- Delivery radius or zone.
- The minimum order: below it the order goes through with a small-order fee.
- Payment success: the order is created `pending` whatever happens to the payment.
- `payment_method` is a free string from the client (:779).

### 1.4 Timeouts and order rules (runner every minute)

**How the runner works**
- It runs every minute (main.go:210-232).
- An advisory lock (46046) makes sure only one server instance runs the order rules (repository/order_control_repository.go:949-962).
- Admin sets the rules with `PUT /admin/order-rules`. Each value is 1-1440 minutes (:133-147; migrations/046_trdin_control.sql:109-119).

| Rule | Default | What happens |
|---|---|---|
| `cancel_unaccepted_minutes` | **NULL = off.** Orders are never auto-cancelled until admin sets it (046:111, 119; :70-79, 971). | **Warn the store:** with `warn_store_first` (default true), at half the time (rounded up), push "Accept order #X now. Orders not accepted within N minutes are cancelled." (:985-1017). **Cancel:** an order still `pending` with no `accepted_at` after N minutes is cancelled with `cancel_reason=store_not_accepted` and `cancelled_by=order_rules`. Anything paid online is refunded in full, charged to `trdin`; an unpaid cash payment is closed and any Trdin credit used is given back; the customer and store are told (:1031-1104). |
| `no_rider_minutes` | 10 (:39) | Only flags the order as "no_rider" on admin's Live orders: the order is `ready` with no rider for N minutes, or the store asked for a rider (:203-206). **Nothing happens automatically.** |
| `rider_still_minutes` | 15 (:40) | The fleet owner gets a push when the rider holding a ready, picked-up or in-transit order hasn't moved for N minutes. With `warn_fleet_first`, that comes at half the time (:977-982, 1106-1140). **There is no automatic release.** |
| Item ran out (fixed, not a setting) | 5 minutes (`StockAnswerMinutes`, out_of_stock.go:17) | A customer who hasn't answered a store's "item ran out" question in 5 minutes: the order goes on without the items, or is cancelled when nothing is left (§2; out_of_stock.go:309-330; order_control_repository.go:966). |

- When auto-cancel is off, Live orders still flags orders not accepted after 10 minutes (:38, 81-87).
- The same tick also makes the weekly payout statements once a week is over (§6; main.go:226-228). That part is outside the advisory lock; each week is made only once (repository/payouts.go:184-190).

### 1.5 Trdin (admin) steps on a live order (`/admin/live-orders/...`, main.go:539-545)

| Step | Allowed when | What it does | Ref |
|---|---|---|---|
| Assign | The order is open and has no rider. The rider must be `is_active` and their fleet not suspended. | Sets the rider and pushes them "New order from Trdin". | :535-572 |
| Re-offer | The order is `ready` with no rider. | Clears every skip, so the order goes back to all riders and to the top of the queue. | :576-602 |
| Release | The order has a rider. | Rider removed. `picked_up`/`in_transit` → `ready`. Never offered to that rider again. Rider and fleet owner told. | :607-663 |
| Cancel | The order is open. | Needs a reason: `store_not_accepted`, `store_cannot_make`, `no_rider`, `rider_problem`, `customer_asked` or `other`. Message up to 500 characters. Refund is `full`, or `part` (more than 0, at most what was paid online). Payer is `store`, `fleet` (only if a rider's fleet is on the order) or `trdin`. Writes an `approved` refund row (method `gateway`). Closes an unpaid cash payment and gives back any Trdin credit used. Customer, store and rider pushed. For COD orders refund and payer are ignored. Support staff have the same step at `POST /desk/orders/:id/cancel`, within their refund limit (§2). | :44, 703-824 |

**Store asks for a rider** (`POST /vendor/orders/:id/ask-rider`)
- Only for the store's own order, when it is `ready` and has no rider.
- It only flags the order for admin; no one is notified (:828-863).

---

## 2. Cancellation

| Who | When | Fee | Money | Ref |
|---|---|---|---|---|
| Customer, themselves (`POST /orders/:id/cancel`) | Only while the order is `pending` **and** the store hasn't accepted (`accepted_at` empty). Reason required: `mistake`, `changed_mind`, `too_long` or `other`. | None | `refund_amount` 0. An unpaid cash payment is closed and any Trdin credit used is given back. Nothing paid by card is refunded (§11). Store and rider (if any) pushed; delivery task cancelled. `cancel_reason` = `customer_<reason>`. | repository/customer_cancel.go:16, 65-110; controllers/order_cancel_controller.go:56-69 |
| Customer, asking Trdin (`POST /orders/:id/ask-cancel`) | After the store has accepted (status past `pending`, or `accepted_at` set) and before pick-up. Reason required: `too_long`, `wrong_address`, `mistake` or `other`; optional note up to 500 characters. | — | Nothing changes on the order except `cancel_asked_on` and `cancel_ask_reason`. Asking again changes nothing ("already"). | customer_cancel.go:17, 33, 120-169 |
| Support agent, supervisor, admin (`POST /desk/orders/:id/cancel`) | Any open order. Same form as admin's Cancel (§1.5). | None | Refund of what was paid online, at most the caller's desk limit (§3.4), charged to store, fleet or Trdin. Cash payment closed, credit given back. | order_control_repository.go:720-824; order_cancel_controller.go:120-136; main.go:713 |
| Store (`PATCH /vendor/orders/:id/status` → `cancelled`) | Up to and including `ready` (order_transitions.go:67). Reason `items_ran_out`, `too_busy`, `closing_early` or `other`; a missing or unknown reason is saved as `other`. | None | **Customer pays nothing.** Anything paid online is refunded in full and charged to the store (refund row `approved`, method `gateway`). Cash payment closed, credit given back. Delivery task cancelled. Customer pushed "You pay nothing"; rider pushed "Don't go to the store". `cancel_reason` = `store_<reason>`. | repository/store_cancel.go:10-85; controllers/storefront_controller.go:453-466 |
| Customer, after a store's "item ran out" (`POST /orders/:id/out-of-stock/answer` with `cancel`) | While the question is open | None | Free. Cash payment closed, credit given back. Store and rider pushed. `cancel_reason` = `out_of_stock`. | repository/out_of_stock.go:185-255, 294-300 |
| System, item ran out | No answer in 5 minutes **and** every line ran out | None | As above, `cancelled_by` = `order_rules`; the customer is pushed too. | out_of_stock.go:215-220, 297-299, 309-330 |
| Rider | Cannot cancel | — | — | |
| Admin (Live orders) | Any open order | None | Full or part refund of what was paid online, charged to store, fleet or Trdin (§1.5) | order_control_repository.go:713-824 |
| System (order rules) | `pending` and not accepted after N minutes, only if the rule is on | None | Full refund of what was paid online, charged to Trdin (§1.4) | order_control_repository.go:1053-1104 |

**Customer cancelling, step by step**
- Before the store accepts: the customer cancels. Once it has accepted, `POST /orders/:id/cancel` answers 409 `STORE_ACCEPTED` (customer_cancel.go:86-88; order_cancel_controller.go:37).
- After it accepts: the customer asks Trdin. Before acceptance that route answers 409 `NOT_ACCEPTED_YET`; once the order is `picked_up` or later, 409 `PICKED_UP` ("it can only be refused at the door") (customer_cancel.go:143-149).
- Asking Trdin opens (or reuses) the customer's support chat, ties it to the order, posts the customer's message ("Please cancel order #X. Reason: …" plus the note) and Trdin's reply ("Your request … is with Trdin's support team. They'll reply here, usually within a few minutes."), then hands the chat to a person (order_cancel_controller.go:71-118; controllers/support_controller.go:56-61).
- An agent then cancels with the desk route, or answers in the chat. There is no "decline" step: a declined request leaves `cancel_asked_on` set (§11).

**Store runs out of items** (`POST /orders/:order_id/out-of-stock` {product_ids}, repository/out_of_stock.go)
- Only the store selling the order (order_cancel_controller.go:138-165), and only before the order is `ready` (409 `STOCK_TOO_LATE`), one open question at a time (409 `STOCK_ASK_OPEN`), and only for items on the order (400 `STOCK_NOT_ON_ORDER`) (:114-143).
- The new bill is worked out at once: the lines that ran out come off, fees and VAT are priced again under the market's billing rules, the coupon discount stays but never more than what is left (:85-100). The customer is pushed: "Go on without it or cancel? If you don't answer in 5 minutes, they'll go on without it." (:170-171).
- **Go on** (`go_on`): lines move to `removed_items`, subtotal, fees, VAT and total are replaced, Trdin credit beyond the new total goes back, and the cash payment is set to what is left (or closed when nothing is left to pay). The store is pushed "carry on without …" (:256-290, 302). Refused when nothing is left (409 `NOTHING_LEFT`).
- **Cancel**: free (above).
- **No answer in 5 minutes**: go on; or cancel when nothing is left. The customer is pushed the outcome (:194-236, 297-305, 309-330).
- Stock counts are not changed.

**Cancellation fees**
- None exist anywhere in code.

**What "refund" means when an order is cancelled**
- For the Trdin, desk, store and auto-cancel paths, a row is inserted into `refunds` with status `approved`, method `gateway`, `paid_by`/`payer_id`, and `orders.refund_amount` and `refund_paid_by` are set.
- **No payment-gateway refund is triggered**, and the card payment's status is not changed (§3.3). These rows can't be taken as credit or bank transfer (§3.3).
- Every cancel path above calls `settleCancelledMoney` (customer_cancel.go:35-47): an unpaid cash payment (`created`/`cod_pending`) becomes `cancelled`, and any Trdin credit the order used goes back to the customer as an `order_return` credit line (repository/refund_flow.go:487-508).
- A cancel through the plain status change (generated `PATCH /orders/{id}/status`, or admin on either status route) does none of this (§1.2).

**What "paid online" means** (`paidOnlineSQL`, order_control_repository.go:478-485)
- Captured minus refunded on non-COD payments, minus earlier live refunds (`approved`, `credited`, `sending`, `sent`) that have no payment (refund_flow.go:29-30).
- COD and Trdin credit count as 0.

**App copy that the backend does not match**
- CA `l10n/app_en.arb:62`: "Orders can be cancelled before the restaurant accepts them" now matches. "Once preparation begins, the order is non-refundable" does not: the customer can ask Trdin, and the desk can refund. "Credited to your original payment method within 5-7 business days" does not: no card refund is ever sent, and refunds are Trdin credit (at once) or a bank transfer within 3 working days (§3.3).
- CA `l10n/app_en.arb:60`: "This order, if cancelled, is non-refundable". Not enforced; Trdin, the desk and store cancels refund what was paid online.

---

## 3. Refunds

### 3.1 How refunds come about

| Path | Who | Limits | Status written | Ref |
|---|---|---|---|---|
| Customer "Request refund" (`POST /refunds`) | Customer, on their own order (optionally naming a payment that belongs to that order) | More than 0 and at most the order total less live refunds already on it. **One open request per order** (409 `REFUND_ALREADY_ASKED`). **No time window and no order-status check.** | `requested`, origin `request` | storefront_repository.go:1292-1343; controllers/storefront_controller.go:558-582 |
| Desk decides a request (`POST /desk/refunds/:id/decide`) | Agent, supervisor or admin. No "take" step: any of them can decide any request. | Approve: amount (0 = what was asked) more than 0, at most the caller's limit, and all live refunds on the order at most the order total. Payer must be chosen. Turn down: note up to 500 characters. | `approved` or `rejected`; customer pushed either way | repository/refund_flow.go:167-265; controllers/refund_desk_controller.go:71-85 |
| Partner refunds a complaint | Restaurant or grocery, while the complaint is `open`/`investigating` | More than 0 and at most the total of the partner's own lines on the order | complaint `resolved`; refund `approved`, charged to that store | complaint_case_repository.go:336-386 |
| Support desk decides a complaint | Agent (only on a case they took), supervisor, admin | At least 0; at most the caller's limit; at most the order **total** (not what was paid online) | complaint `resolved`, or `closed` when the refund is 0 and the culprit is customer/nobody; refund `approved` with payer | support_desk_repository.go:531-596 |
| Trdin or desk cancels an order | Admin; agent/supervisor within their limit | Full, or part up to what was paid online | `approved`, method `gateway` | order_control_repository.go:713-824 |
| Store cancels | Store | All that was paid online, charged to the store | `approved`, method `gateway` | store_cancel.go:35-67 |
| Auto-cancel | System | All that was paid online, charged to Trdin | `approved`, method `gateway` | order_control_repository.go:1053-1104 |
| Gateway refund (`POST /payments/:id/refund`) | Admin only | More than 0 and at most captured minus already refunded. Partial refunds allowed. | payment → `partially_refunded` or `refunded`. **No `refunds` row is written.** | main.go:643; controllers/payment_v2_controller.go:268-286 |

**Refund statuses** (refund_flow.go:18-30; migrations/056_order_gap_fixes.sql:25-46)
- `requested` → `approved` or `rejected`.
- `approved` → `credited` (Trdin credit), or `sending` → `sent` (bank transfer).
- "Live" refunds, which count against the order total and payouts: `approved`, `credited`, `sending`, `sent`.

### 3.2 Who decides customer requests

- **The support desk.** `GET /desk/refunds?list=to_decide|to_send|done` (main.go:724-725; refund_flow.go:125-152):
  - `to_decide`: `requested`, oldest first;
  - `to_send`: `sending` (bank transfers waiting for admin), by send-by date;
  - `done`: everything else, newest first, last 200.
- The answer includes each tab's count and the caller's limit. Admin sees bank details in full; others see only the IBAN's last 4 (refund_desk_controller.go:55-69; refund_flow.go:117-119).
- Approving charges the refund to the payer and asks the customer to choose credit or bank: "Your refund of X for order #N is approved. Choose Trdin credit or a bank transfer." (refund_flow.go:255-263).
- Turning down pushes "Trdin looked at your refund request … and couldn't approve it." plus the note (:204-217).
- The customer sees their refunds (newest 100, IBAN last 4) in `GET /my-refunds` (main.go:721; refund_flow.go:390-411).

### 3.3 How the money goes back

**The customer chooses** (`POST /refunds/:id/method`, refund_flow.go:267-358; main.go:723)
- Only on their own `approved` refund, once; it can't be changed after.
- **Trdin credit** (`credit`): status `credited`, and the amount is added to the customer's credit at once (:330-338).
- **Bank transfer** (`bank`): account name 3-100 characters; IBAN checked as a Saudi IBAN (`sa_iban`: SA + 22 digits, mod-97) (400 `IBAN_INVALID`, with an Arabic message); the bank's name is read from the IBAN's bank code where known (:293-305; pkg/market/bank.go:5-27). Status becomes `sending` with `send_by` = today + 3 working days, counting Sunday to Thursday (`BankSendDays`, refund_flow.go:32-33, 274-284, 339-348).
- **Admin sends it** by bank outside the system and records it with `POST /admin/refunds/:id/sent` {reference} (3-60 characters): status `sent`, and the customer is pushed "Trdin sent your refund … Reference X." (refund_flow.go:360-388; main.go:726). No code checks `send_by`.

**Which refunds can be chosen**
- Approved customer requests and complaint refunds (partner or desk).
- **Not** refunds from cancels (method `gateway`) or requests that named a payment: 409 `REFUND_TO_CARD` "this refund goes back to the card it was paid with" (refund_flow.go:324-326). No code sends those to the card, so they stay `approved` (§11).

**Trdin credit** (`customer_credit`, migrations/056_order_gap_fixes.sql:48-60)
- Each addition (`refund`, `order_return`) and each use (`order`, negative) is one row; the balance is the sum (refund_flow.go:428-434).
- `GET /my-credit`: balance and last 50 lines (refund_flow.go:436-460; main.go:722).
- Used at checkout only when the app sends `use_credit: true`, up to the order total (§1.3).
- Given back when the order is cancelled, or when an "item ran out" leaves a total below the credit used (§2).
- No expiry, no cash-out, no transfer.

**Other routes**
- The only code that calls a card gateway is admin's `POST /payments/:id/refund`. Neither app calls it.
- The gateway is a mock (only when `PAYMENTS_MOCK_GATEWAY=on`). HyperPay and PayTabs are stubs. With no gateway, card payments and refunds answer 503 (main.go:165-174; payments/gateway_providers_stub.go:24-57).
- COD refunds are "handled in cash", per a code comment on the gateway route (controllers/payment_v2_controller.go:271). In practice a COD customer's refund is credit or bank transfer through the request or complaint paths.
- **Partial refunds:** admin and desk cancels ("part"), complaint decisions, request decisions (any amount within the limits) and the gateway route.

### 3.4 Who pays for a refund (`paid_by`, `payer_id`)

**Who pays**
- On a complaint, by culprit (`payerFor`, support_desk_repository.go:503-526): restaurant or grocery → that store's business id; rider → the rider's fleet (`fleet`); anything else, or nothing found → `trdin`.
- On a request or a Trdin/desk cancel, the deciding person picks `store`, `fleet` (only when a rider's fleet is on the order) or `trdin` (refund_flow.go:238-254; order_control_repository.go:764-780).
- Store cancel → the store. Auto-cancel → Trdin.
- Every refund row now records `paid_by` and `payer_id` (migrations/056_order_gap_fixes.sql:31-36; complaint_case_repository.go:373-386).

**Where the charge is taken off**
- **The weekly statement** of the week the refund was decided (`decided_on`), for live refunds charged to a store or fleet (§6; repository/payouts.go:228-231, 331-336).
- The old all-time figures still subtract only `complaints.refund_amount` and `orders.refund_amount`, so approved customer requests don't show there: `/vendor/payout-summary` (repository/analytics_repository.go:249-264), the fleet payout summary (repository/delivery_vendor_repository.go:530-542) and admin Reports.
- **Not taken off `/grocery/payout-summary`**, which is broken anyway (§6).

**Desk refund limits** (migrations/043_support_team.sql:18, 30-31; support_desk_repository.go:141-182)
- Apply to complaint decisions, refund-request decisions and desk cancels (controllers/support_desk_controller.go:24-41).
- **Agent:**
  - their own `support_staff.refund_limit`, which defaults to 100;
  - the settings value `agent_refund_limit` (100) is used only if they have no staff row.
- **Supervisor:**
  - the larger of their own limit and `supervisor_refund_limit` (500).
- **Admin:**
  - no limit.
- **Set by admin:**
  - between 0 and 100,000 (:209-211, 277-279).
- Over the limit: 403 `OVER_LIMIT`.

---

## 4. Complaints

### 4.1 Filing (`POST /complaints`, controllers/storefront_controller.go:514-538; repository/storefront_repository.go:1218-1260)

**Fields**
- Required: `description` (non-empty).
- Optional:
  - `order_id`: must be the customer's own order.
  - `complaint_type`: free text, not validated. The customer app offers `food_quality`, `missing_item`, `wrong_order`, `delivery_delay`, `other` (CA views/screens/order_details_screen.dart:302-317).
  - `priority`: defaults to `medium`.
  - `requested_refund`: at most the order total; refused when there's no order.
  - `photo_urls`: up to 5; the rest are dropped.
- **The customer app sends no photos and no requested refund.**

**What is not checked**
- Photos are never required.
- There is no time window and no order-status check: a complaint can be filed on an undelivered order.

**Partner deadline**
- With an order: `partner_due_on` = created + **2 hours** (storefront_repository.go:1243; migrations/041_complaint_desk.sql:36).

**Status values**
- `open`, `investigating`, `escalated`, `resolved`, `closed` (migrations/022_complaints_escalated_status.sql:6-7).

**Complaints without an order** (storefront_repository.go:1236-1252)
- There is no partner to ask first, so the complaint goes **straight to Trdin's support desk**: status `escalated`, `escalated_on` = now, `escalated_by` = `customer`, no partner deadline.
- The desk's case lists read complaints with `LEFT JOIN orders`, so these show in the desk "waiting" list (complaint_case_repository.go:71-74, 128, 176; support_desk_repository.go:405-406).
- Partner and fleet lists still join orders, so they never see them (which is right: no partner is involved).
- **The desk can take them but can't decide them**: Decide reads the order's total and fails when there is no order (support_desk_repository.go:558-561). See §11.
- The reply to the customer still says `"status": "open"` (storefront_repository.go:1258).

### 4.2 Stages and who acts

**Stages** (complaint_case_repository.go:28-34, 139-151)

| Stage | Database state |
|---|---|
| `open` | `open` or `investigating` |
| `with_trdin` | `escalated` |
| `with_admin` | `escalated` with `needs_admin` |
| `resolved` | `resolved` or `closed` |

**Who can act at each step**

| Step | Who | Rule | Ref |
|---|---|---|---|
| Partner refunds | Store that sold lines on the order | Stage must be `open`; refund at most its own lines' total; charged to it (refund row with `paid_by`/`payer_id`, which the customer then takes as credit or bank transfer, §3.3) | complaint_case_repository.go:336-386 |
| Partner asks Trdin | Same | Stage must be `open`; sets `escalated` and keeps the partner's side as `partner_reply` | :389-408 |
| Partner sets status | Same, `PATCH /complaints/:id/status` | Only `pending`→`open`, `accepted`→`investigating`, `rejected`→`closed`. `resolved` or any refund is refused (`ErrComplaintRefundElsewhere`) | repository/vendor_support_repository.go:175-180, 365-385 |
| Overdue | Anyone on the desk | After 2 hours the case appears in the desk "waiting" list. Taking it moves it to `escalated` (`escalated_by=overdue`). **No background job escalates it.** | support_desk_repository.go:403-406, 455-471 |
| Desk takes | Agent | Must be unassigned (or already theirs), not with admin, and `escalated` or overdue | :455-471 |
| Desk decides | Agent (own case), supervisor or admin | Culprit must be `restaurant`, `grocery`, `rider`, `customer`, `trdin` or `nobody`; refund rules in §3 | :37, 531-596 |
| Send to admin | Desk | Sets `needs_admin` and stores the suggested culprit and refund | :600-619 |
| Admin decides | Admin, via `/desk/cases/:id/decide` | Only admin can decide `with_admin` cases (:555-557) | |
| Reassign | Supervisor or admin | To any active staff member; re-opens it as `escalated` | :474-492 |
| Desk 2-hour target | — | From `escalated_on`: overdue after 2 hours (only for desk lists and stats) | :410 |
| Fleet resolves | Fleet whose rider delivered the order | Only `open`/`investigating`, not with admin, no agent assigned, and culprit rider/fleet/blank. No refund. | delivery_vendor_repository.go:303-345 |
| Fleet escalates | Same | Sets `escalated`, priority `critical`, `escalated_on` (if not set) and `escalated_by = fleet`. It lands in the desk's waiting list and counts as overdue 2 hours later. **It does not set `needs_admin`**, although the note and the reply say "Escalated to admin" (internal/server/delivery_vendor_handlers.go:227; §11). | :350-385 |
| Fleet update | Same | `open`→`investigating` plus a note | :388+ |

**Legacy admin resolve** (`POST /admin/complaints/{id}/resolve`, internal/server/admin_handlers.go:144-176; admin_repository.go:555-573)
- Sets `resolved` with any `refund_amount`.
- It has no cap, no payer and no refunds row.
- It is only called by an unrouted VA `admin_complaints_screen.dart`.

### 4.3 Appeals and penalties tied to complaints

**Penalties**
- **No automatic penalty, suspension or partner action follows from a complaint.**
- Complaints only feed:
  - counts on admin partner control (repository/partner_control_repository.go:69, 92);
  - the rider fleet score, where only complaints with `culprit='rider'` count, at weight 5 (repository/fleet_score_repository.go:18-24, 124).

**Appeals**
- There is **no appeal of a complaint decision.** A resolved or closed complaint cannot be re-opened by any route.
- Appeals exist only for partner actions (§7.3), and admin decides them. That is where "Trdin has the final say" is enforced.

---

## 5. Payments

### 5.1 Payment methods

**What exists in code**
- Constants: `cod`, `mada`, `visa`, `mastercard`, `applepay`, `tabby`, `tamara`, `stcpay` (models/payment_v2.go:12-21).
- Trdin credit (§3.3) is not a payment method: it is taken off the order at checkout with `use_credit`, and the customer pays the rest by the chosen method.

**How methods are handled**
- `POST /payments` accepts any non-empty method. Anything that isn't `cod` goes to the card gateway.
- An order counts as cash if its method is `cod` or contains "cash" (repository/payment_v2_repository.go:573-576).

**Card payments**
- Only the order's customer may pay. The amount is the order's `total_amount` less any Trdin credit it used, in SAR (controllers/payment_v2_controller.go:68; repository/payment_v2_repository.go:564-593).
- One live payment per order, with an idempotency key (controllers/payment_v2_controller.go:45-86).
- The card flow is an immediate sale (:104-146).
- **There is no real gateway in production:** card payments answer 503 `NO_GATEWAY` (:100-103).

**Customer app "Payments" screen**
- It lists Google Pay, Paytm, PhonePe, Mobikwik, Amazon Pay and Cash On Delivery.
- Saved cards are "not backed by anything server-side" (CA views/screens/payment_options_screen.dart:13-28).

**Payment statuses** (models/payment_v2.go:166-197)

| Kind | Path |
|---|---|
| Card | created → processing / pending_3ds → captured → partially_refunded / refunded |
| COD | created → cod_pending → cod_collected → cod_reconciled |
| Terminal | refunded, cod_reconciled, failed, expired, cancelled, voided |

- `expired` and `voided` are never set by any code. `cancelled` is now set on an unpaid cash payment when its order is cancelled (§2), or when an "item ran out" leaves nothing to pay in cash (repository/customer_cancel.go:38-42; out_of_stock.go:279-282).

**Background jobs and webhooks**
- **Status-poll backstop:** every 2 minutes it polls payments stuck in processing or 3DS for more than 10 minutes (main.go:199; repository/payment_v2_repository.go:279-283).
- **Webhooks:** HMAC-SHA256 in `X-Signature`; refused if no secret is set (payments/gateway_mock.go:77-84).

### 5.2 COD (cash on delivery)

**Payment record**
- A `cod_pending` payment is created at checkout for cash orders, for the order total **less any Trdin credit used**. When credit covers the whole order, no cash payment is created and the rider collects nothing (controllers/storefront_controller.go:251-262; repository/payment_v2_repository.go:588-593).
- If creating it fails it is only logged, and the order still stands.
- When an "item ran out" and the customer goes on, the cash payment is changed to the new amount left to pay (repository/out_of_stock.go:271-285).

**When the rider delivers**
- Marking a cash order `delivered` requires `cashCollected: true`; otherwise 400 `CASH_NOT_COLLECTED` "collect X SAR cash…".
- The payment then becomes `cod_collected` (storefront_controller.go:434-451).
- The alternative is `POST /payments/:id/cod/collect`, which only the order's rider or an admin may call (payment_v2_repository.go:190-201).

**Cancelled cash orders**
- The cash payment becomes `cancelled` on every cancel path in §2 (`settleCancelledMoney`, customer_cancel.go:35-47), but not when the order is cancelled by a plain status change (§1.2).

**Cash the riders hold, and handing it in**
- `GET /admin/fleets/:id/cash-held` (admin): per rider of that fleet, the cash on delivery they collected (`cod_collected`) and haven't handed in, with the order numbers and when the oldest was collected, most cash first (repository/payouts.go:726-771; main.go:736).
- `POST /admin/riders/:id/cash-handed-in` (admin, rider profile id): marks **all** of that rider's collected cash payments `cod_reconciled` and returns the total (payouts.go:773-803; main.go:737). There is no part hand-in.
- `POST /payments/:id/cod/reconcile` (admin) still reconciles one payment (main.go:645).
- Cash a fleet's riders still hold is taken off the fleet's weekly statement (§6).

**Not enforced in code**
- A cash limit per rider.
- A deadline to hand in cash.

### 5.3 Fees, VAT, tips, coupons (repository/billing_repository.go; migrations/027_billing_config.sql:41-43)

**Saudi Arabia (SA, SAR), the default region**

| Item | Value |
|---|---|
| VAT | 15% |
| Handling fee | 10, always charged |
| Delivery fee | 30, free when subtotal ≥ 150 |
| Small-order fee | 5, when subtotal < 25 (min order) |

**How the total is worked out** (billing_repository.go:193-241)
- taxable = subtotal + fees − discount, floored at 0
- VAT = taxable × rate
- total = taxable + VAT + tip
- **The tip is not subject to VAT.**
- An unknown region falls back to SA (:93-114).
- Admin edits the values with `PUT /admin/billing-config/:region`.

**Not in code**
- **Surge fee, late-night fee, membership or subscription.**
- Membership amounts exist only in `scripts/post_seed_07_membership_config.sql` option items. Pricing never reads them; the customer app only displays them.

**Tips**
- 0-500 (§1.3).
- Tips on a week's delivered orders are paid out on the weekly statement: to the fleet, or to each rider when the fleet pays its riders through Trdin (§6; repository/payouts.go:378-407).

**Coupons** (repository/coupon.go)
- Taken from `discount_campaigns` with `status='active'`, inside their start and end dates.
- Either platform-wide or belonging to a vendor in the cart.
- Flat or percent, with a cap, never more than the subtotal; subtotal must be at least `min_order_value`.
- If several apply, the biggest wins (:50-129).
- **Not enforced:** per-user or total use limits, and first-order rules (`segment` is read but unused, :121).

**Invoices**
- The invoice uses a fixed 15% VAT on an amount that includes the tip (controllers/payment_v2_controller.go:153; models/payment_v2.go:162). This doesn't match the order's VAT.
- The ZATCA VAT number is the placeholder `300000000000003` (payments/zatca.go:23, 30).

---

## 6. Payouts and settlements

**Weekly statements** (repository/payouts.go; controllers/payout_controller.go; migrations/056_order_gap_fixes.sql:62-112)
- **No money is moved by code.** Trdin pays each statement by bank outside the system; admin records it.
- Every Monday, once the week before is over, the every-minute runner makes one statement per store, per fleet, and per rider when the rider's fleet pays through Trdin (main.go:226-228; payouts.go:129-151).
  - It makes every finished week since the last one made; the very first time, only last week. Weeks before that never get statements.
  - Admin can make a finished week at once with `POST /admin/payouts/make` {week}; a week not yet over answers 400 `WEEK_NOT_OVER` (payouts.go:153-162; main.go:730).
  - Each week is made only once (`payout_weeks`, :184-190).
- A week is Monday to Sunday by **delivery time** (the order's last `delivered` step), and only `delivered` orders count (:96-103).

| Who | How the week's net is worked out | Ref |
|---|---|---|
| Restaurant, grocery (each store) | gross = price × quantity of **that store's own lines** on orders delivered that week; − commission at **that store's own** `commission_rate` (default 15%); − live refunds charged to the store and decided that week | payouts.go:218-262 |
| Fleet | trips × the fleet's trip rate (set per fleet by Trdin; empty = SAR 12) + tips on those trips − live refunds charged to the fleet and decided that week − **all** cash its riders hold now (`cod_collected`) + cash from the fleet's previous statement that has since been handed in. One payment covers its riders too: Trdin never pays a rider directly | :264-418 |
| Rider share (only when the fleet pays through Trdin) | trips × the fleet's rider trip rate + tips + that week's fleet rewards. Shown on the fleet's statement (`details.riders`, `rider_shares`) and to the rider (`GET /delivery/rider-payout` → `weeks`); not a statement of its own and not taken off the fleet's payout: the fleet pays its riders out of it. | :378-399 |

**How fleets pay their riders**
- `PUT /delivery-vendor/rider-payout` {mode, rider_trip_rate} (fleet owner; `GET` reads it) (payouts.go:683-711; main.go:740-741):
  - `cash` (default): the fleet pays its riders itself, outside Trdin. Tips and rewards stay in the fleet's statement.
  - `trdin`: Trdin works out each rider's pay (trips × the rider trip rate, tips, rewards) and shows it to the rider and the fleet; the money still goes to the fleet in its one weekly payment, and the fleet pays its riders. The rider trip rate must be more than 0 and at most 1000 (400 `RIDER_PAYOUT`).
- Before making the week, the finished reward weeks of fleets that pay through Trdin are saved, so riders' shares include them (:163-177).
- Changes count from the next statement.

**Trdin's settings per fleet** (admin)
- Trip rate: `PUT /admin/fleets/:id/trip-rate` {rate}; more than 0 and at most 1000, or null for the default SAR 12 (400 `TRIP_RATE`) (payouts.go:20-22, 663-681; main.go:734).
- `GET /admin/fleets/:id/pay` reads trip rate, rider payout mode, rider rate and the shift rule (:621-656; main.go:733).
- Shift rule: `PUT /admin/fleets/:id/shift-rule` {require_shift} (§7.4; payouts.go:713-724; main.go:735).
- Cash held: `GET /admin/fleets/:id/cash-held` (§5.2).

**Statuses** (:24-32, 420-462)
- `to_pay`: net more than 0. The owner is pushed "Your payout for the week of … is X." (:209-214).
- `owed`: net below 0. The partner's next statement adds it in (`carried_in`) and the owed one becomes `carried`.
- `nothing`: net 0.
- `paid`: admin recorded it paid.

**Paying** (`POST /admin/payouts/:id/paid` {reference}, payouts.go:586-619; main.go:732)
- Only a `to_pay` statement (409 `PAYOUT_NOT_DUE`); bank reference 3-60 characters.
- **Refused while Trdin's `hold_payouts` is live** on that partner, or, for a rider's statement, on the rider's fleet (409 `PAYOUT_HELD`) (:471-473, 605-607).
- The owner is pushed "Trdin sent your payout of X … Reference R."
- The bank details are copied from the partner's `bank_details` when the statement is made (IBAN, account name; bank name from the IBAN code) (:105-127).

**Who sees what**
- Admin: `GET /admin/payouts?week=YYYY-MM-DD&list=to_pay|paid|owed|nothing` (latest week by default), with the total to pay and how many are on hold; full IBAN (payout_controller.go:47-74; payouts.go:500-533).
- Partner (store owner, fleet owner, rider): `GET /partner/payouts` (own statements, newest 60, IBAN last 4) and `GET /partner/payouts/:id` with the orders it counts (payouts.go:535-584; main.go:738-739).

**Commission**
- Default 15% on restaurants, groceries and fleets (migrations/024_partner_commission_rate.sql:3-4).
- Admin sets 0-100 (repository/admin_repository.go:754-770).
- Statements use each store's own rate. The old `/vendor/payout-summary` uses only the seller's oldest store's rate (analytics_repository.go:22-27).
- **The fleet commission is never used;** fleets are paid by trip rate.

**Not charged to anyone**
- Coupon discounts: the store's gross is its list prices, so Trdin carries the discount.

**The old all-time figures, still routed**
- These are unchanged, are not the statements, and nothing marks them paid. They still read refunds from `complaints` and `orders` only (§3.4) and use SAR 12 a trip whatever the fleet's rate.
- The partner app still reads them, not `/partner/payouts` (VA `features/fleet/fleet_api.dart:446`; `core/network/api_endpoints.dart:41`).

| Who | How it is worked out | Ref |
|---|---|---|
| Restaurant (and grocery via `?role=`) `/vendor/payout-summary` | gross = qty × price of the seller's own lines on **delivered** orders; net = gross × (1 − commission) − refunds charged to them. `role` defaults to `grocery`. | repository/analytics_repository.go:234-290; controllers/analytics_controller.go:88 |
| Grocery `/grocery/payout-summary` | **Broken:** it filters `status='completed'` (not an order status) and `restaurant_id` (grocery orders use `outlet_id`), so it always shows 0. It ignores refunds and holds. | repository/grocery_repository.go:358-440 |
| Fleet `/delivery-vendor/payout-summary` | delivered trips × 12 SAR − fleet rewards − refunds charged to the fleet | repository/delivery_vendor_repository.go:511-574 |
| Rider `/delivery/payout-summary` | delivered trips × 12 SAR + fleet rewards. No hold check. | repository/delivery_analytics_repository.go:30, 331-359 |

- Their payout date is the next reconciliation run, by default daily at 02:00 Asia/Riyadh (repository/payout_date.go:16-36; migrations/008_payments_v2.sql:84-86), not the weekly Monday.
- Their status: `on_hold` when a live `hold_payouts` action exists, `scheduled` when the amount is more than 0, otherwise `pending`.
- Admin Reports still works fleet payouts out as trips × 12 less refunds (repository/admin_reports_repository.go:687-704).

**Reconciliation**
- It compares Trdin's own ledger against its own payments, with no gateway file.
- It moves no money (payment_v2_repository.go:334-395).

---

## 7. Partner defaults and penalties

### 7.1 Store

| Situation | What the system does | Ref |
|---|---|---|
| Doesn't accept | Only if admin turned on `cancel_unaccepted_minutes`: warning at half the time, then auto-cancel with a full refund paid by Trdin (§1.4). Otherwise admin's Live orders shows "not_accepted" after 10 minutes. Until it accepts, the customer may cancel free (§2). | order_control_repository.go:971-976 |
| Item out of stock | `POST /orders/:order_id/out-of-stock`, before `ready`: the customer is asked to go on without the items (bill worked out again) or cancel free; no answer in 5 minutes goes on without them (§2). Stock counts are not changed. | controllers/order_cancel_controller.go:138-180; repository/out_of_stock.go |
| Switches itself "closed" | Saved in `vendor_store_status` (one switch per owner). Add-to-cart and checkout answer 409 `STORE_CLOSED`; the restaurant list shows it closed and lists it after open stores (§1.3). | analytics_repository.go:294-317; store_hours.go:55-132 |
| Store hours | Enforced the same way, at market time, overnight hours allowed (§1.3) | store_hours.go:41-94; join_apply.go:291-297, 404-411 (where they are saved) |
| Cancels | Reason `items_ran_out`, `too_busy`, `closing_early` or `other`. The customer pays nothing; anything paid online is refunded in full and charged to the store; customer and rider are told (§2). | store_cancel.go:10-85 |
| Dish times | 1-6 time windows and optional weekdays (Asia/Riyadh); enforced at add-to-cart and checkout | models/dish_times.go:35, 232-243; storefront_repository.go:387, 589 |

### 7.2 Rider

**Offers**
- Only `ready` orders with no rider are offered, newest re-offers first and then oldest, up to 50.
- Orders this rider skipped are left out (repository/delivery_repository.go:227-233).

**Claiming** (`POST /delivery/available/:orderId/claim`, internal/server/delivery_handlers.go:185-230; repository/delivery_repository.go:274-318)
- The rider must be `is_active` and their fleet not suspended (delivery_handlers.go:199-209).
- The rider must also (repository/rider_rules.go:44-79):
  - be **online** (409 `RIDER_OFFLINE` "go online to take orders");
  - be on a **booked shift running now**, when Trdin turned on `require_shift` for their fleet (409 `NOT_ON_SHIFT`);
  - carry **fewer than 2 open orders** (`MaxRiderOrders = 2`; open = not delivered or cancelled) (409 `RIDER_FULL`) (:11-25).
- The rider's row is locked during the claim, so two quick claims can't both pass the limit; the claim itself is atomic (delivery_repository.go:283-307).
- `GET /delivery/limits` tells the app: online, carrying, max, shift required, on shift, can take (rider_rules.go:33-67; delivery_handlers.go:472-486; main.go:626).
- **Not required:** any radius.
- **Admin's Assign doesn't check these** (online, shift, 2-order limit), only `is_active` and fleet not suspended (order_control_repository.go:533-572).

**Skipping**
- A skip is permanent for that rider (delivery_repository.go:228-233, 321-333).

**Going online and offline**
- Going online is refused if the fleet is suspended, the rider is suspended, or the rider isn't approved (repository/delivery_analytics_repository.go:368-405).
- **Going offline is refused while the rider holds an open order**: 409 `HOLDING_ORDERS` "finish your orders, or ask your fleet to hand them to another rider, before going offline" (:385-394; controllers/delivery_analytics_controller.go:119-120).
- Trdin suspending the rider or the fleet still takes riders offline whatever they hold (partner_actions_repository.go:175, 188).

**Asking for a hand-over** (`POST /delivery/ask-handover`, rider_rules.go:81-123; main.go:627)
- Logs `handover_asked` on each of the rider's open orders and pushes the fleet owner "X asks you to hand N order(s) to another rider."
- Refused when the rider has no open orders (409 `NOTHING_TO_HAND`) or no fleet (409 `NO_FLEET` "call Trdin support").
- It releases nothing: the fleet (or Trdin) still has to release the order.

**Doesn't pick up or deliver**
- The fleet gets a "hasn't moved" push (§1.4). **No automatic release.**
- Release is manual, by admin or by the fleet (§1.5). The fleet's release takes the rider's latest open order (order_control_repository.go:667-698).

**Arrived at store**
- Once per rider. No geofence (repository/store_arrival.go:25-79).

### 7.3 Partner actions (Trdin) — repository/partner_actions_repository.go

**What can be done to whom** (:40-45)

| Partner | Actions |
|---|---|
| Restaurant, grocery | warn, stop_orders, suspend, hold_payouts |
| Fleet | warn, suspend, hold_payouts |
| Rider | warn, suspend, remove_from_fleet |

**Rules for issuing an action** (:206-300)
- Admin only.
- Reason is required, up to 500 characters; private note up to 1000.
- Days 0-365, where 0 means until lifted. Days are ignored for warn and remove_from_fleet.
- No second live action of the same kind.

**Effects**
- **suspend:**
  - Sets `is_active=false`.
  - Rider: all open orders are released and the rider goes offline.
  - Fleet: all riders go offline, but **their orders are not released**.
  - Store: open orders untouched.
- **remove_from_fleet:**
  - Releases the rider's orders, cancels future shift bookings and clears the fleet.
  - **`is_active` stays true.**
- **stop_orders and suspend** block checkout (§1.3).
- The catalogue hides `stop_orders` stores and inactive stores.

**Warnings and notices**
- A warning stays live until acknowledged.
- `/partner/notices` lists the partner's live actions.

**Appeals** (:634-655, 484-529)
- One appeal per action, up to 1000 characters, only while the action is live.
- `remove_from_fleet` can't be appealed.
- Admin decides: `reinstated` (the action is lifted) or `kept`. The partner is told either way.
- **There is no time window beyond "while live".**

**Ending**
- Timed actions end automatically through the every-minute runner (`liftEnded`, :420-445).
- Lifting a suspension re-activates the partner unless another suspension still holds, but **does not put riders back online** (:359-386).

**Fleet acting on its own rider**
- **Suspend:** reason up to 500 characters, **no duration** (:662-719). Refused if:
  - the rider holds an open order;
  - the rider is already inactive;
  - Trdin ever reinstated that rider on appeal.
- **Reinstate:** blocked while a Trdin suspension is live (:723-781).
- A fleet's suspension does not cancel shift bookings.

### 7.4 Shifts (repository/shift_repository.go)

**Admin sets the shifts**
- Name up to 40 characters, ISO days 1-7, start different from end (overnight allowed), capacity 1-500 riders **per fleet** (:170-202).
- Fleet mode is common shifts or the fleet's own shifts (:554-636).
- Editing or deleting a shift cancels future bookings that no longer fit (`shift_changed` / `shift_deleted`, :458-548).

**Riders book**
- Today plus 6 days only (`shiftDays = 7`, :37).
- The rider must be active. The shift must be on and running that day, not yet started, with room left. No overlapping bookings.
- **No weekly cap.**
- Cancelling is allowed any time until the shift starts, with no penalty (:765-866).

**What shifts gate**
- **Claiming orders, only for fleets Trdin puts on shifts.** Admin sets `require_shift` per fleet with `PUT /admin/fleets/:id/shift-rule` {require_shift}; default off (migrations/056_order_gap_fixes.sql:20-23; repository/payouts.go:713-724; main.go:735).
- With it on, a rider of that fleet claims only while they have a `booked` booking on an active, not-deleted shift whose start has passed and whose end hasn't (an end at or before the start runs into the next day) (rider_rules.go:27-31).
- Going online is not gated by shifts.
- `GET /delivery/shifts` returns hour buckets of past deliveries, not these shifts.

### 7.5 Fleet rewards and fleet score

**Who sets rewards**
- The fleet owner only (`PUT /delivery-vendor/rewards`) (repository/fleet_rewards_repository.go:83-120).

**Reward limits**

| Reward | Limits |
|---|---|
| Daily trip steps | 1-5 steps, up to 100 trips, up to 10,000 each |
| Rush windows | 1-4 windows, up to 1,000 per trip |
| Best riders | top 1-50, prize up to 100,000 |
| Streak | 2-30 days, up to 10,000 |
| Weekly cap | 0 means no cap |

**When rule changes apply**
- Changes start **next Monday**, except the very first rules, which start at once (:295-317).

**Fleet score weights** (repository/fleet_score_repository.go:18-24)

| Factor | Weight |
|---|---|
| Trips | 30 |
| On-time | 25 |
| Accepted % | 15 |
| Hours online | 15 |
| Rating | 10 |
| Complaints | 5 |

---

## 8. Support desk and Trdin Assist

### 8.1 Chat statuses

**Statuses**
- `bot` → `waiting_agent` → `with_agent` → `resolved` (migrations/036_support_chat.sql:3-8, 30-31).
- `needs_admin` marks a chat sent up to admin (043:39-41).

**How chats open and close**
- A customer has one open chat at a time.
- After `resolved`, the next message starts a new chat (repository/support_repository.go:104-106).

### 8.2 How the bot answers (pkg/assist/assist.go; controllers/support_controller.go)

**Matching**
- Keyword and trigram matching against each topic's titles and examples.
- Answer when the score is ≥ 0.45 **and** more than 0.03 ahead of the runner-up.
- Suggest (up to 3) when ≥ 0.22. Otherwise fallback (assist.go:58-79, 86).
- The bot only sends topic texts or its own fixed lines (support_controller.go:40-73).

**Messages**
- 1-1000 characters (:359-361).
- Language comes from `Accept-Language`: `ar*` gives Arabic, anything else English.
- Topics are cached for 1 minute (:263-275).

**Misses**
- Each miss raises the count by 1. The second miss in a row says "I'm not able to help… Shall I pass it to a person?"
- **Misses never hand off automatically**: "it never hands off unasked" (:211-218).
- Typing about the topic it just answered counts as "didn't help" and offers a person (:138-160).

**`human` topic** (action `handoff`)
- If the bot hasn't tried yet, it first asks "what's it about?" with suggestions.
- Asking again hands the chat to a person (:197-205).
- The "Talk to a person" button (`POST /support/chat/handoff`) hands off at once (:629-652).

**Order-aware topics** (`about_order`: where_order, refund, cancel, order_issue, payment_issue)
- The bot works out which order the customer means (:442-518).
- An order the customer names is confirmed first. If several match, the customer picks.
- Otherwise it uses the chat's linked order, or the only order from the last 30 days, or lists up to 5 to choose from.
- "Where is my order" uses the latest order of the **last 1 day** that isn't delivered or cancelled (support_repository.go:392-403).

**Actions**
- `cancel`: on a delivered order it says it can't be cancelled and offers a refund; on a cancelled order it points to Refund status; otherwise it offers a person (support_controller.go:183-194).
- `refund_status`: adds the "Request refund" order chip and a link to Refunds (:177-182).

### 8.3 Handoff, auto-assign, requeue

**Handoff** (support_repository.go:190-197)
- Only from `bot`. Stamps `handed_off_on` once.

**Auto-assign** (:202-217)
- Only when `assign_mode='auto'` (the default) and the chat is not `needs_admin`.
- Picks an online, active staff member whose `handles` include `chats`, with the fewest open chats, then the one whose last chat is oldest.
- If nobody is online, the chat waits in the queue.

**Requeue** (:221-248)
- A `with_agent` chat with no agent message since handoff, for longer than `unanswered_minutes` (default 3; admin may set 1-60), goes back to `waiting_agent` and is auto-assigned again. It may go back to the same agent.
- **This only runs when someone loads a chat queue** (`Queue`, :289). It is not a background job.

**Claim** (:252-266)
- Works on a `bot` or `waiting_agent` chat, or one the caller already has.
- Replying also claims the chat (support_controller.go:711-728).

**Resolve** (support_repository.go:269-284)
- Works on a waiting chat or the caller's own chat. Posts "Our team marked this as resolved…".

**Going on break or offline** (support_desk_repository.go:354-389)
- **Chats:** returned to the queue when going offline, or on break if `move_chats_on_break` (default true).
- **Complaints:** escalated complaints not with admin are returned on offline, or on break unless `keep_complaints_on_break` (default false).

### 8.4 Roles

| Role | `user_type` | Can do | Ref |
|---|---|---|---|
| Agent | `support_agent` | `/desk/*`: chats (queue, claim, reply, resolve, send to admin) and complaint cases (take, decide own up to their limit, send to admin) | main.go:665-680 |
| Supervisor | `support_supervisor` | Agent's rights plus decide any case (not those with admin), reassign, overview, team, limit ≥ 500 | support_desk_controller.go:43-49; support_desk_repository.go:162-171, 552-557 |
| Admin | `admin` | Everything, no refund limit. Only admin decides `with_admin` cases. Manages the team (`POST/PATCH /admin/support/team`, settings). Uses `/admin/support/chats/*`. | main.go:655-659, 681-683 |

**How staff are added**
- Staff are created by admin, with a random password.
- They set their own through "Forgot password" (support_desk_repository.go:185-261).
- Languages: en, ar, hi. Handles: chats, complaints, partner_help.

**`handles` is not checked on `/desk/*` routes**
- Any staff member can work chats or complaints whatever their `handles` say. `handles` only matters for chat auto-assign.

---

## 9. Account basics

### Sign-up

**Customer** (`POST /auth/signup`, internal/server/auth_handlers.go:93-140)
- Email and password only.
- **No email code, no password rule, no format check.**

**Partner** (`/auth/signup/start|resend|confirm`, internal/server/signup_code.go; repository/pending_signup.go)
- A 6-digit email code that lasts 10 minutes (:27).
- Up to 5 sends per 10 minutes per email.
- Resend only within 1 hour of starting.
- 5 wrong codes per sign-up.
- Pending sign-ups are deleted after 24 hours.
- Password: 8-72 characters with a letter and a digit.
- Saudi mobile: +966 5XXXXXXXX.
- An email that already has an account gets the same answer as a new one; the owner is emailed instead.

### Login

**Email and password**
- Locked after 10 wrong passwords per email in 15 minutes (repository/auth_throttle.go:34).

**Login code**
- 6 digits, lasts 5 minutes, single use, 5 guesses (repository/otp_repository.go:49-75, 117-145).
- At most 5 codes per user per 10 minutes. **No resend cooldown on the server.**

**Mobile code login**
- An unknown number gets a **customer account created before the code is checked** (auth_handlers.go:169-178).
- **SMS is not connected**, so mobile codes never arrive (utils/otp.go:168-174).

### Password reset (auth_handlers.go:291-375)
- A 6-digit `pwd_reset` code by email, lasting 5 minutes.
- The answer is the same whether or not the account exists.
- 5 sends per 10 minutes.
- New password: 8 or more characters only.

### Logout and account deletion
- Logout does nothing on the server: JWTs aren't revoked and the FCM token stays.
- **There is no account deletion** (`DeleteUser` is not routed).

### Addresses (`/api/address*`, routes/routes.go:34-38)
- Limited to the user's own addresses.
- **Not enforced:** a maximum count, required fields, a map pin, a default address.
- `PUT /address/:id` uses the `id` in the request body, not the one in the path (controllers/address_conroller.go:50-56).

### Delivery area
- **No radius, zone or city check anywhere.**
- The grocery `service_area` (2, 3 or 5 km) is only stored.
- The joining city list is Riyadh only (pkg/market/market.go:207).

---

## 10. Partner onboarding

### Joining steps (`/join/*`, repository/join_repository.go:55-60)

| Role | Steps |
|---|---|
| Restaurant, grocery | about → business → location (map pin and opening hours required) → documents |
| Rider | about (includes an **invite code from an active fleet**) → vehicle → bank (IBAN; no bank letter) |
| Fleet | company → documents |

**What each step checks** (:308-368, 546-561, 711-781; pkg/market)
- Saudi ID or Iqama with a Luhn check.
- Store and fleet documents: CR (10 digits), VAT (15 digits, 3…3), Balady licence (stores only), IBAN `SA`+22 with mod-97 check.
- Expiry dates must be after today.
- Uploads must be the partner's own `kyc/<uid>/…` image or PDF.

**Statuses**
- `draft`, `submitted`, `needs_fix`, `rejected`, `approved` (:77, 158-176).
- Editing is locked only while `submitted` or `approved`. **A rejected partner may edit and send again** (:183).

### Admin review

**Approve** (`POST /admin/approvals/:id/approve`, admin_repository.go:99-163)
- Only on a pending approval whose profile still exists.
- Sets KYC to verified and `is_active=true`.

**Ask to fix** (`POST /admin/approvals/:id/ask-fix`, repository/join_admin.go:74-118)
- Note 5-500 characters, naming one step of that role.
- That step must be redone before sending again.
- **The partner is emailed** (controllers/join_controller.go:36-45).

**Turn down** (`/reject`, admin_repository.go:206-258)
- Optional note, shown in `GET /join/draft`.

**Notifications**
- **Approve and turn-down send no email or push.**

**Riders**
- Riders get **no Trdin approval row**. Their own fleet approves or rejects them (`/delivery-vendor/riders/:id/approve|reject`), with no reason captured and no notification (repository/delivery_vendor_repository.go:175-219).
- Ask-to-fix is not available for riders.

### Onboarding board (repository/onboarding_repository.go)

**Stages**
- `no_form` (with step `at_<step>`, `at_review` or `fix_<step>`), `turned_down`, `not_set_up`, `taken_off`.

**Remind**
- Subject 1-150 characters, message 1-4000.
- **At most once per 12 hours per partner.**
- Refused if the partner was taken off. Recorded only if the email was sent (:48, 552-599).

**Call**
- Outcome: will_finish, needs_help, not_interested or no_answer. Note up to 500 characters (:531-549).

**Take off**
- Reason: not_interested, unreachable, mistake or other ("other" needs a note).
- The partner comes back automatically if they move a step afterwards (:437-499).
- Put-back needs no input.

### Before approval
- Stores are inactive: hidden from the catalogue and unable to add products (repository/food_products_repository.go:32-71).
- Riders can't claim orders or go online.

---

## 11. Gaps and inconsistencies

### Fixed by the December 2026 changes (migration 056)
- **Customer refund requests were a dead end.** The desk now decides them (`/desk/refunds`), and the customer takes Trdin credit or a bank transfer that admin records as sent (§3).
- **Store cancel lost money handling.** On `PATCH /vendor/orders/:id/status` it now takes a reason, refunds what was paid online from the store's payout, closes the cash payment, cancels the delivery task and tells customer and rider (§2). The generated route still bypasses it (gap 3 below).
- **Customers couldn't cancel at all.** They cancel free until the store accepts, then ask Trdin through the support chat (§2).
- **The "closed" switch and store hours had no effect.** Both now refuse add-to-cart and checkout (409 `STORE_CLOSED`), and lists show and sort by `is_open` (§1.3).
- **Out-of-stock did nothing for the customer.** The customer now chooses go on (bill worked out again) or cancel free, with a 5-minute default (§2).
- **Rider safeguards:** riders now claim only while online, with at most 2 open orders, and only on a booked shift when the fleet's shift rule is on; they can't go offline holding orders, and can ask their fleet to hand orders over (§7.2).
- **A COD payment stayed `cod_pending` after its order was cancelled.** Every cancel path in §2 now closes it (but see gap 3).
- **Payouts were display-only.** Weekly statements now exist, with carry-over of what is owed, a paid record with bank reference, `hold_payouts` blocking payment, a fleet/rider split, per-fleet trip rates, and tips paid out (§6).
- **Complaints without an order were invisible.** They now go straight to the desk (§4.1), but see gap 15.
- **Fleet "escalate" never counted as overdue.** It now sets `escalated_on` and `escalated_by = fleet` (§4.2), but see gap 16.
- **No Trdin credit or bank refund existed.** Both now exist (§3.3).

### Money
1. **Refunds to cards never happen.**
   - Cancel refunds (Trdin, desk, store, auto-cancel) are written as method `gateway`, and a customer request that named a payment is treated the same. They can't be taken as credit or bank transfer (409 `REFUND_TO_CARD`, repository/refund_flow.go:324-326), and no code sends them to the card, so they stay `approved` forever.
   - They are still charged to the store's or fleet's weekly statement (repository/payouts.go:228-231, 331-336), so a partner can pay for a refund the customer never receives.
   - Only admin's `POST /payments/:id/refund` calls a gateway; no app uses it.
2. **Card payments need gateway keys.** Production has no gateway (only the mock with `PAYMENTS_MOCK_GATEWAY=on`; HyperPay and PayTabs are stubs), so card payments and gateway refunds answer 503 (main.go:165-174). Orders still move forward whether or not a card payment succeeded.
3. **Cancelling by a plain status change skips all money handling.** The generated `PATCH /orders/{id}/status` (any store) and admin on either status route only set `cancelled`: no reason, no refund, no notifications, the delivery task stays open, the cash payment stays `cod_pending`, and **Trdin credit used on the order is not given back** (internal/server/order_handlers.go:33-88; controllers/storefront_controller.go:453-455; repository/storefront_repository.go:1129-1170).
4. **Customer cancel and "item ran out" never refund a card.** Customer self-cancel sets `refund_amount` 0 (repository/customer_cancel.go:89-93), and the out-of-stock cancel or lower bill writes no refund for anything paid online (out_of_stock.go:237-290). Harmless while cards are off; wrong once they work.
5. **Fleet cash held is taken off more than once.** Each statement subtracts *all* cash the fleet's riders hold at that moment, and adds back only cash from the *previous* statement's list that has since been handed in (payouts.go:337-375). Cash held for two weeks is subtracted twice and returned once.
6. **The old payout figures are still served and still shown.** `/vendor/payout-summary`, `/delivery-vendor/payout-summary`, `/delivery/payout-summary` and admin Reports are all-time totals at SAR 12 a trip, read refunds only from `complaints`/`orders` (so approved customer requests are missing), ignore per-fleet trip rates, cash held and rider shares, and give a daily payout date (§6). The partner app still reads them, not `/partner/payouts` (VA `features/fleet/fleet_api.dart:446`). `/grocery/payout-summary` still always shows 0.
7. **Coupon discounts are charged to no one** (Trdin carries them; store gross is list prices).
8. **VAT mismatch.** The invoice takes VAT out of an amount that includes the tip at a fixed 15%; the order's VAT excludes the tip.
9. **Two clocks.** Store hours use the Go clock in Asia/Riyadh (repository/store_hours.go:93), but payout weeks, the shift rule and the bank-refund send-by date use the database's `localtimestamp` (payouts.go:134, 157; rider_rules.go:28-31; refund_flow.go:340-346). The app never sets the database session time zone (db/db.go), so these agree only if the database runs in Riyadh time.
10. **"Item ran out" prices with the default region's billing**, not the region the order was placed under (out_of_stock.go:90-95). Only SA exists today.

### Orders and partners
11. **Auto-cancel is off by default.** `cancel_unaccepted_minutes` is NULL, so unaccepted orders wait forever unless admin sets it.
12. **A customer's request to cancel has no answer step.** Support either cancels with `POST /desk/orders/:id/cancel` or replies in the chat; nothing records a refusal, `cancel_asked_on` stays set, and asking again only says "already" (customer_cancel.go:150-153). The desk cancel route works on any open order, whether or not the customer asked.
13. **Rider limits apply only to riders claiming.** Admin's Assign (Live orders) and `POST /orders/{id}/assign-delivery` don't check online, shift or the 2-order limit (repository/order_control_repository.go:533-572; repository/order_repository.go:309-333). Trdin suspending a rider or fleet takes riders offline even while they hold orders.
14. **Other rider and partner gaps still open:**
    - no radius, and no automatic release when a rider stalls;
    - a fleet suspension doesn't release its riders' orders; a store suspension leaves its open orders untouched;
    - suspensions don't cancel shift bookings (only `remove_from_fleet` does);
    - `remove_from_fleet` leaves the rider `is_active`, so the rider can still claim orders with no fleet (a rider with no fleet can't be on a shift, but the shift rule only applies through a fleet);
    - Trdin can't suspend a rider whose fleet already suspended them (same-kind live-action check), which cuts against "Trdin has the final say";
    - no delivery-area limit anywhere, even though the joining city list is Riyadh only.

### Complaints and support
15. **The desk can't decide a complaint without an order.** Decide reads the order's total and fails when there is no order row (support_desk_repository.go:558-561), so these cases can be taken but not settled (an answer of 500). The customer is also told `"status": "open"` while it is stored `escalated` (storefront_repository.go:1258).
16. **Fleet "escalate" still doesn't reach admin.** It doesn't set `needs_admin`, so it lands in the agents' waiting list, while the note and the reply say "Escalated to admin" (delivery_vendor_repository.go:368; internal/server/delivery_vendor_handlers.go:227).
17. **No complaint appeal or re-open.** No automatic penalties tie complaints to partner actions.
18. **Legacy admin resolve** (`POST /admin/complaints/:id/resolve`) bypasses the desk's caps, payer and refund row.
19. **Overdue complaints and unanswered chats are only re-routed when someone opens a list.** There is no background job.
20. **The `handles` setting isn't enforced on `/desk/*`** (now including `/desk/refunds` and `/desk/orders/:id/cancel`). The agent refund default in settings (100) is effectively unused, because the per-staff column defaults to 100.

### Accounts and onboarding
21. **Account weaknesses:**
    - customer sign-up has no email check or password rule;
    - mobile login creates an account before the code is checked;
    - SMS isn't sent;
    - no account deletion;
    - logout doesn't revoke the token.
22. **Old sign-up routes** (`POST /grocery/onboarding`, `/delivery/onboarding`, `/restaurant/register*`) still create profiles that never reach admin. `/api/v1/is-user-registered` is listed as public but has no route, and the partner app still calls it.
23. **No notification** on approve, turn-down or a fleet's review of a rider.

### Dead code
24. `RefundController`, `PaymentController` and `PaymentMethodController` are never constructed. `StorefrontRepository.GetRefunds` is no longer routed (`/my-refunds` now goes to the refund desk) (storefront_repository.go:1345).
25. The HyperPay and PayTabs stubs.
26. The `expired` and `voided` payment statuses are never set.
27. `PayoutsHeld()` has no callers outside tests (the statements check holds in their own query, payouts.go:471-473).
28. Shadowed generated delivery routes (main.go:611-619 vs 787).
29. The unrouted VA `admin_complaints_screen.dart`.
30. `out_for_delivery` has a rank but isn't a valid status, so nothing can set it.

### Customer app copy
31. The Payments screen lists Indian wallets (Paytm, PhonePe and others). The Membership card shows amounts the backend never applies.
32. The cart's cancellation text (CA `l10n/app_en.arb:60, 62`) still says "non-refundable" once preparation begins and promises a refund to the original payment method in 5-7 business days (§2).

---

## 12. Current help topics (migrations/057_help_topics_rewrite.sql)

**Seeding and edits**
- 036 seeded 14 topics once (`ON CONFLICT DO NOTHING`). 057 rewrites them and adds 5, setting each row whole (`ON CONFLICT DO UPDATE`). Nothing else edits topics, so 057 is the source of truth.
- After changing topics, re-measure with `cmd/assisteval` and copy the thresholds to `pkg/assist/onnxembed/doc.go`. Last run (057, 190 held-out questions plus 12 off-topic): 57% answered right first time, 95% right or offered as a suggestion, 4 wrong (2%). Thresholds: Answer 0.915, Suggest 0.84, Tie 0.02.

| id (action) | Answer says (EN, short) | Based on |
|---|---|---|
| where_order (order_status) | Latest order, tap to see it live. | support_repository.go LatestActiveOrder |
| delivery_code | 4-digit Delivery code on the tracking screen; give it only once you have the order. | CA track_order_screen.dart _DeliveryCodeCard; order_transitions.go |
| refund (refund_status) | Request refund on the order; after approval pick Trdin credit (at once) or bank transfer (3 working days); follow it in Refund Status. | §3 |
| order_issue (offer_handoff) | Report an issue on the order; store has 2 hours, then Trdin support; or Talk to a person. | CA order_details_screen.dart; 041_complaint_desk.sql |
| cancel (cancel) | Cancel order is free until the store accepts; then Ask Trdin to cancel; not after pickup. | §2 |
| out_of_stock | Go on without it (pay less) or Cancel the order free; no answer in 5 minutes goes on without it. | repository/out_of_stock.go |
| trdin_credit | Credit from refunds; Use Trdin credit at checkout takes it off first, rest in cash; comes back if the order is cancelled. | §5.2 |
| payment_issue (offer_handoff) | Talk to a person. | handoff only |
| change_address | My Account > Addresses to add or delete; pick it in the cart; can't change after the store accepts. | CA address screens (editing a saved address isn't available) |
| payment_method | Cash to the rider; Trdin credit first. | production is cash on delivery only |
| favourites, order_history | Unchanged from 036. | §12 of the earlier snapshot |
| store_closed | Store is closed; menu viewable; store page shows when ordering opens. | §1.3 |
| mix_cart | Grocery items can join a food order; one restaurant per order. | storefront_repository.go CART_MANY_RESTAURANTS |
| free_delivery | Membership isn't on sale yet; the cart shows the delivery fee. | no membership in pricing |
| human (handoff), greeting, thanks | Unchanged text; more examples. | |
| join_partner | Download the Trdin Partner app and choose how you work with Trdin. | partner app joining (055) |

**Arabic brand spelling**: "تردين" everywhere. 057 fixes the seed's "ترِدن"; both apps' `app_ar.arb` were fixed on 2026-12-08 (partner app 31 × "ترِدن" and 8 × "تريدن"; customer app 7 × "ترِدن" and 3 × "تردن").

---

## 13. Suggested new help topics (answers only state what the code does)

**Written before 056 and 057.** Several are now covered by §12 topics; check the rest against §1-7 before using them:
- "Can I cancel my order myself?" is now wrong: the customer cancels free until the store accepts, and after that asks Trdin from the order (§2).
- "Why was my order cancelled?" is incomplete: the store can cancel (the customer pays nothing), an item can run out, and the customer can cancel (§2).
- "Why can't I order from this store?" is incomplete: a store that is switched off or outside its hours now answers `STORE_CLOSED`, with when it opens (§1.3).
- "How do I pay cash on delivery?" is incomplete: the rider collects the total less any Trdin credit used (§5.2).
- Under "Topics to hold back": refund timelines (Trdin credit at once, bank transfer within 3 working days), a wallet (Trdin credit now exists) and customer self-cancel are now supported by the code (§3.3, §2).
- In §12, the verdicts for `refund` (#2) and `cancel` (#3) are out of date too: requests are now decided on the desk, and agents can cancel.

| Question | Answer the code supports | Source |
|---|---|---|
| Can I cancel my order myself? | "You can't cancel an order in the app. Tap Talk to a person and our team will look at it. Once an order is delivered or already cancelled, it can't be cancelled." | order_transitions.go:45-52; support_controller.go:183-194 |
| Why was my order cancelled? | "If a store doesn't accept your order in time, the order is cancelled automatically and anything you paid online is refunded. Trdin may also cancel an order, for example if the store can't make it or no rider is available." (Only state the first part if admin has turned on auto-cancel.) | order_control_repository.go:44, 1032-1080 |
| How much is delivery? When is it free? | "Delivery is 30 SAR, and free when your items come to 150 SAR or more. A 10 SAR service fee applies to every order, and orders under 25 SAR have a 5 SAR small-order fee. VAT is 15%; tips aren't taxed." (Read live values from `/config/billing`.) | migrations/027_billing_config.sql:41; billing_repository.go:193-241 |
| Is there a minimum order? | "No, but orders under 25 SAR have a 5 SAR small-order fee." | billing_repository.go:193-241 |
| How much can I tip? | "You can tip from 0 up to 500 SAR per order." | order_transitions.go:198; storefront_repository.go:648-651 |
| Can I order from two restaurants at once? | "One restaurant per order. You can add grocery items to the same order." | storefront_repository.go:480-484, 543-545 |
| Why can't I add this dish? | "Some dishes are only available at certain times of day. Try again during those hours." | storefront_repository.go:548-552; models/dish_times.go |
| Why can't I order from this store? | "This store isn't taking orders right now. Please try another store or come back later." | storefront_repository.go:639-647; controllers/storefront_controller.go:226-227 |
| My coupon doesn't work | "A coupon only works while it's active, on stores it covers, and when your order meets its minimum." | repository/coupon.go:50-129 |
| What is the delivery code? | "Your order has a 4-digit delivery code in the app. Give it to the rider only when you have your order — they need it to complete delivery." | order_transitions.go:203-210; storefront_controller.go:271-299, 419-423 |
| How do I pay cash on delivery? | "Choose cash on delivery at checkout and pay the rider the order total when it arrives." | storefront_controller.go:243-254, 424-442 |
| How do I report a problem with an order? | "Open the order and tap Report an issue, pick what went wrong and describe it. The store has 2 hours to respond; after that, Trdin's support team takes it over." | CA order_details_screen.dart:224-337; migrations/041_complaint_desk.sql:36; support_desk_repository.go:393-406 |
| Where can I see my complaints? | (Only if the app shows `GET /my-complaints`.) "Your reported issues and their status appear under your complaints." | storefront_repository.go:1212-1221 |
| I forgot my password | "On the sign-in screen tap Forgot password, enter your email and we'll send a 6-digit code. It's valid for 5 minutes." | internal/server/auth_handlers.go:291-375; repository/otp_repository.go:49-75 |
| My code isn't arriving / it says too many attempts | "Codes expire after 5 minutes and allow 5 tries; after that request a new one. You can request up to 5 codes in 10 minutes." | otp_repository.go:33-35, 69, 117-123 |
| Do you deliver to my area? | (No code supports a yes or no.) Best: offer handoff. Do **not** promise coverage. | none: no area check exists (§9) |

**Topics to hold back until the code supports them**
- Refund timelines (for example "5-7 business days").
- Membership.
- Wallet.
- Saved cards.
- Account deletion.
- Customer self-cancel.
