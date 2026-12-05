package repository

// approvalLive is a SQL condition on approvals aliased "a": true when the
// store, fleet or rider it's about still exists. An approval left behind by
// a deleted profile can't be approved into anything, so it isn't counted
// as waiting or listed for admin.
const approvalLive = `(CASE a.entity_type
  WHEN 'restaurant' THEN EXISTS (SELECT 1 FROM restaurants x WHERE x.id = a.entity_id)
  WHEN 'grocery' THEN EXISTS (SELECT 1 FROM grocery_profiles x WHERE x.id = a.entity_id)
  WHEN 'delivery_vendor' THEN EXISTS (SELECT 1 FROM delivery_vendor_profiles x WHERE x.id = a.entity_id)
  WHEN 'delivery' THEN EXISTS (SELECT 1 FROM delivery_profiles x WHERE x.id = a.entity_id)
  ELSE false END)`
