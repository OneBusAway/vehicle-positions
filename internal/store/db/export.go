package db

// InsertLocationPointSQL is the SQL text of InsertLocationPoint, exported for
// SaveLocationHistory's pgx.Batch, which cannot reach this package's
// generated const. This file is hand-written: sqlc regenerates the others in
// this package from query.sql, but not this one. Referencing the generated
// const means a rename fails to compile and a query change flows through
// with no second copy of the text (#1086).
const InsertLocationPointSQL = insertLocationPoint
