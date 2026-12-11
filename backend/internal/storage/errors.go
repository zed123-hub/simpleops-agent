package storage

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsUniqueViolation 判断错误是不是“违反唯一约束”（PostgreSQL 错误码 23505），
// 业务代码用它把“名字重复”这类冲突翻译成看得懂的提示。
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
