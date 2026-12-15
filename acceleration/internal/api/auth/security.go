package auth

import "github.com/GetStream/Vision-Agents/acceleration/internal/auth"

// ActivitySecurity marks an activity read operation accepting a ManageAuth JWT with either
// "manage" or "activity:read" scope.
var ActivitySecurity = []map[string][]string{{"ManageAuth": {auth.ScopeManage}}, {"ManageAuth": {auth.ScopeActivityRead}}}

// StaffTag keeps an operation out of every generated SDK: it is Stream's, not a customer's.
const StaffTag = "Staff"
