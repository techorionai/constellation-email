package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/templates"
)

// templateKeyIndex is the name of the unique constraint of the key.
const templateKeyIndex = "templates_key_key"

// Templates is the PostgreSQL repository of the templates.
type Templates struct {
	pool *pgxpool.Pool
}

var _ templates.Repository = (*Templates)(nil)

// NewTemplates makes the repository.
func NewTemplates(pool *pgxpool.Pool) *Templates { return &Templates{pool: pool} }

// Unavailable tells whether err means that the store cannot serve requests. See
// unavailable for the errors that count.
func (r *Templates) Unavailable(err error) bool { return unavailable(err) }

const templateColumns = `id, key, description, subject, text_body, html_body, variables, created_at, updated_at`

type variableJSON struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

func encodeVariables(vars []domain.Variable) ([]byte, error) {
	out := make([]variableJSON, 0, len(vars))
	for _, v := range vars {
		out = append(out, variableJSON{Name: v.Name, Required: v.Required})
	}
	return json.Marshal(out)
}

func scanTemplate(row pgx.Row) (domain.Template, error) {
	var (
		t    domain.Template
		text *string
		vars []byte
	)
	if err := row.Scan(&t.ID, &t.Key, &t.Description, &t.Subject, &text, &t.HTML, &vars, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return domain.Template{}, err
	}
	if text != nil {
		t.Text = *text
	}
	var raw []variableJSON
	if err := json.Unmarshal(vars, &raw); err != nil {
		return domain.Template{}, fmt.Errorf("read the variables of a template: %w", err)
	}
	t.Variables = make([]domain.Variable, 0, len(raw))
	for _, v := range raw {
		t.Variables = append(t.Variables, domain.Variable{Name: v.Name, Required: v.Required})
	}
	t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	return t, nil
}

// Insert adds a template. It joins the transaction in the context.
func (r *Templates) Insert(ctx context.Context, t domain.Template) error {
	vars, err := encodeVariables(t.Variables)
	if err != nil {
		return err
	}
	_, err = clientpg.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO templates (id, key, description, subject, text_body, html_body, variables, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		t.ID, t.Key, t.Description, t.Subject, t.Text, t.HTML, string(vars), micro(t.CreatedAt), micro(t.UpdatedAt))
	switch {
	case err == nil:
		return nil
	case violates(err, templateKeyIndex):
		return templates.ErrKeyTaken
	default:
		return wrap("insert template", templates.ErrUnavailable, err)
	}
}

// GetForUpdate returns a template and locks its row.
func (r *Templates) GetForUpdate(ctx context.Context, id string) (domain.Template, error) {
	t, err := scanTemplate(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`SELECT `+templateColumns+` FROM templates WHERE id = $1 FOR UPDATE`, id))
	return templateResult(t, err, "lock template")
}

// Update writes the changeable fields of a template.
func (r *Templates) Update(ctx context.Context, t domain.Template) error {
	vars, err := encodeVariables(t.Variables)
	if err != nil {
		return err
	}
	_, err = clientpg.Conn(ctx, r.pool).Exec(ctx, `
		UPDATE templates SET description = $2, subject = $3, text_body = $4, html_body = $5, variables = $6, updated_at = $7
		WHERE id = $1`,
		t.ID, t.Description, t.Subject, t.Text, t.HTML, string(vars), micro(t.UpdatedAt))
	return wrap("update template", templates.ErrUnavailable, err)
}

// Delete removes a template and returns it.
func (r *Templates) Delete(ctx context.Context, id string) (domain.Template, error) {
	t, err := scanTemplate(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`DELETE FROM templates WHERE id = $1 RETURNING `+templateColumns, id))
	return templateResult(t, err, "delete template")
}

// Get returns a template.
func (r *Templates) Get(ctx context.Context, id string) (domain.Template, error) {
	t, err := scanTemplate(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`SELECT `+templateColumns+` FROM templates WHERE id = $1`, id))
	return templateResult(t, err, "get template")
}

// GetByKey returns the template with the key.
func (r *Templates) GetByKey(ctx context.Context, key string) (domain.Template, error) {
	t, err := scanTemplate(clientpg.Conn(ctx, r.pool).QueryRow(ctx,
		`SELECT `+templateColumns+` FROM templates WHERE key = $1`, key))
	return templateResult(t, err, "get template by key")
}

// List returns a page of templates, newest first.
func (r *Templates) List(ctx context.Context, after *templates.Cursor, limit int) ([]domain.Template, error) {
	var (
		rows pgx.Rows
		err  error
	)
	conn := clientpg.Conn(ctx, r.pool)
	if after == nil {
		rows, err = conn.Query(ctx,
			`SELECT `+templateColumns+` FROM templates ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	} else {
		rows, err = conn.Query(ctx,
			`SELECT `+templateColumns+` FROM templates WHERE (created_at, id) < ($1, $2)
			 ORDER BY created_at DESC, id DESC LIMIT $3`, micro(after.CreatedAt), after.ID, limit)
	}
	if err != nil {
		return nil, wrap("list templates", templates.ErrUnavailable, err)
	}
	defer rows.Close()
	out := []domain.Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, wrap("scan template", templates.ErrUnavailable, err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list templates", templates.ErrUnavailable, err)
	}
	return out, nil
}

func templateResult(t domain.Template, err error, op string) (domain.Template, error) {
	if err != nil {
		return domain.Template{}, notFoundOr(op, templates.ErrUnavailable, templates.ErrNotFound, err)
	}
	return t, nil
}
