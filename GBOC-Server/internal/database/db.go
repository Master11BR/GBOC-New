// Package database dá acesso ao banco do Server: SQLite ou PostgreSQL, com o mesmo SQL.
//
// Regras do SQL usado no Server:
//   - parâmetros $1, $2... (convertidos para "?" no SQLite);
//   - datas são sempre parâmetros no formato TimeLayout, em horário local, como no Server em Python;
//   - somas levam CAST, porque o PostgreSQL devolve NUMERIC em SUM(BIGINT).
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gboc-server/internal/config"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// TimeLayout: largura fixa, para a comparação de texto no SQLite valer como comparação de data.
const TimeLayout = "2006-01-02T15:04:05.000000"

// Row é uma linha com os nomes das colunas.
type Row = map[string]any

// DB é a conexão com o banco escolhido.
type DB struct {
	sql  *sql.DB
	kind string
	path string
}

// Q é o que DB e Tx têm em comum.
type Q interface {
	Rows(ctx context.Context, query string, args ...any) ([]Row, error)
	Exec(ctx context.Context, query string, args ...any) (int64, error)
}

// Tx é uma transação.
type Tx struct {
	tx   *sql.Tx
	kind string
}

// Open abre o banco e cria ou completa as tabelas.
func Open(ctx context.Context, c *config.Config) (*DB, error) {
	db := &DB{kind: c.Database}
	var err error
	if c.Database == "postgres" {
		if db.sql, err = sql.Open("pgx", c.PostgresDSN()); err != nil {
			return nil, err
		}
		db.sql.SetMaxOpenConns(20)
		db.sql.SetMaxIdleConns(5)
		db.sql.SetConnMaxLifetime(time.Hour)
	} else {
		db.path = c.SQLitePath
		if err := os.MkdirAll(filepath.Dir(db.path), 0o750); err != nil {
			return nil, err
		}
		q := url.Values{}
		q.Add("_pragma", "busy_timeout(15000)")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Add("_pragma", "foreign_keys(1)")
		q.Set("_txlock", "immediate")
		if db.sql, err = sql.Open("sqlite", sqliteURI(db.path)+"?"+q.Encode()); err != nil {
			return nil, err
		}
		db.sql.SetMaxOpenConns(8)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.sql.PingContext(pingCtx); err != nil {
		db.sql.Close()
		return nil, fmt.Errorf("não foi possível abrir o banco %s: %w", db.Name(), err)
	}
	if err := db.migrate(ctx); err != nil {
		db.sql.Close()
		return nil, fmt.Errorf("criar tabelas em %s: %w", db.Name(), err)
	}
	return db, nil
}

// sqliteURI monta o endereço do arquivo; "#", "?" e "%" no nome da pasta precisam de escape.
func sqliteURI(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows: file:///F:/pasta/arquivo.db
	}
	return "file://" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
}

// Close fecha as conexões.
func (d *DB) Close() error { return d.sql.Close() }

// Ping confere se o banco responde.
func (d *DB) Ping(ctx context.Context) error { return d.sql.PingContext(ctx) }

// Name é o nome do banco para as telas.
func (d *DB) Name() string {
	if d.kind == "postgres" {
		return "PostgreSQL"
	}
	return "SQLite"
}

// Size devolve o tamanho do banco em bytes.
func (d *DB) Size(ctx context.Context) int64 {
	if d.kind == "postgres" {
		r, err := One(ctx, d, "SELECT pg_database_size(current_database()) AS n")
		if err != nil || r == nil {
			return 0
		}
		return Int(r["n"])
	}
	var n int64
	for _, s := range []string{"", "-wal"} {
		if fi, err := os.Stat(d.path + s); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// Rows executa uma consulta.
func (d *DB) Rows(ctx context.Context, query string, args ...any) ([]Row, error) {
	query, args = rewrite(d.kind, query, args)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// Exec executa um comando e devolve as linhas alteradas.
func (d *DB) Exec(ctx context.Context, query string, args ...any) (int64, error) {
	query, args = rewrite(d.kind, query, args)
	res, err := d.sql.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Tx executa fn numa transação; erro ou pânico desfaz tudo.
func (d *DB) Tx(ctx context.Context, fn func(*Tx) error) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(&Tx{tx: tx, kind: d.kind}); err != nil {
		return err
	}
	return tx.Commit()
}

// Rows executa uma consulta na transação.
func (t *Tx) Rows(ctx context.Context, query string, args ...any) ([]Row, error) {
	query, args = rewrite(t.kind, query, args)
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// Exec executa um comando na transação.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (int64, error) {
	query, args = rewrite(t.kind, query, args)
	res, err := t.tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// LockTable impede escrita de outra conexão até o fim da transação. No SQLite a transação
// já começa com a trava de escrita (_txlock=immediate).
func (t *Tx) LockTable(ctx context.Context, table string) error {
	if t.kind != "postgres" {
		return nil
	}
	_, err := t.tx.ExecContext(ctx, "LOCK TABLE "+table+" IN SHARE ROW EXCLUSIVE MODE")
	return err
}

// One devolve a primeira linha, ou nil se não houver nenhuma.
func One(ctx context.Context, q Q, query string, args ...any) (Row, error) {
	rows, err := q.Rows(ctx, query, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// rewrite troca $N por "?" no SQLite, repetindo o argumento quando o SQL repete o número.
func rewrite(kind, query string, args []any) (string, []any) {
	if kind == "postgres" {
		return query, args
	}
	var b strings.Builder
	out := make([]any, 0, len(args))
	for i := 0; i < len(query); i++ {
		if query[i] != '$' {
			b.WriteByte(query[i])
			continue
		}
		j := i + 1
		for j < len(query) && query[j] >= '0' && query[j] <= '9' {
			j++
		}
		n, _ := strconv.Atoi(query[i+1 : j])
		if n < 1 || n > len(args) {
			b.WriteByte('$')
			continue
		}
		b.WriteByte('?')
		out = append(out, args[n-1])
		i = j - 1
	}
	return b.String(), out
}

func collect(rows *sql.Rows) ([]Row, error) {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		r := make(Row, len(cols))
		for i, c := range cols {
			switch v := vals[i].(type) {
			case []byte:
				r[c] = string(v)
			case time.Time:
				r[c] = v.Format(TimeLayout)
			case int64:
				if r[c] = v; types[i].DatabaseTypeName() == "BOOLEAN" { // o SQLite guarda 0 e 1
					r[c] = v != 0
				}
			default:
				r[c] = v
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Now é o horário local no formato do banco.
func Now() string { return Stamp(time.Now()) }

// Ago é o horário local de d atrás.
func Ago(d time.Duration) string { return Stamp(time.Now().Add(-d)) }

// Stamp formata uma data para o banco, em horário local.
func Stamp(t time.Time) string { return t.In(time.Local).Format(TimeLayout) }

// ErrTime indica data que não foi entendida.
var ErrTime = errors.New("data inválida")

// ParseTime entende as datas enviadas pelos agentes. Data sem fuso é horário local.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, l := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(l, s); err == nil {
			return t.In(time.Local), nil
		}
	}
	for _, l := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%w: %q", ErrTime, s)
}

// Int converte o valor de uma coluna.
func Int(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case bool:
		if x {
			return 1
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n
		}
		f, _ := strconv.ParseFloat(x, 64)
		return int64(f)
	}
	return 0
}

// Float converte o valor de uma coluna.
func Float(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return float64(Int(v))
}

// Str converte o valor de uma coluna; nil vira "".
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	return fmt.Sprint(v)
}
