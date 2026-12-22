package postgres

import (
	"strconv"
	"strings"
)

// query collects the conditions that a request has, so that the planner sees only those.
type query struct {
	sql  string
	args []any
}

func newQuery(sql string, args ...any) *query { return &query{sql: sql, args: args} }

func (q *query) and(condition string, args ...any) { q.add(" AND "+condition, args...) }

// add replaces each ? with the number of its argument.
func (q *query) add(sql string, args ...any) {
	for _, arg := range args {
		q.args = append(q.args, arg)
		sql = strings.Replace(sql, "?", "$"+strconv.Itoa(len(q.args)), 1)
	}
	q.sql += sql
}
