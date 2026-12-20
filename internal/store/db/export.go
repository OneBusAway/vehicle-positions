package db

// InsertLocationPointSQL is the SQL text of InsertLocationPoint, exported for
// SaveLocationHistory's pgx.Batch, which cannot reach this package's
// generated const. This file is hand-written: sqlc regenerates the others in
// this package from query.sql, but not this one. Referencing the generated
// const means a rename fails to compile and there is no second copy of the
// text (#1086). The arguments are still listed by hand in
// SaveLocationHistory, in the order of InsertLocationPointParams, so a change
// to the columns has to be made there too.
// TestStore_SaveLocationHistory_KeepsEveryColumn catches the two out of step.
const InsertLocationPointSQL = insertLocationPoint
