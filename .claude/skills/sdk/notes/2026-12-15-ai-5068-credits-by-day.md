Stream staff can read every organization's credit per UTC day and kind with `listCreditsByDay` (`GET /v1/manage/credits`). It is a `Staff` operation with a management JWT (`manage` or `activity:read`), like `listUsageByDay`, and it returns a `CreditDayPage` of `CreditDay` items, paged by cursor.

No SDK wraps this one. Go, JavaScript and Python leave `Staff` operations out when they generate; .NET, Ruby, Rust and PHP still generate them (see the `Staff` note in the sdk skill).
