package httpapi

import (
	"context"
	"errors"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// errNoBody is the error of a request with no body that needs one. The strict
// handler gives a body pointer for each request with a body, so this error is
// a safety net.
var errNoBody = errors.New("the request has no body")

func variablesIn(in []gen.TemplateVariable) []domain.Variable {
	out := make([]domain.Variable, 0, len(in))
	for _, v := range in {
		out = append(out, domain.Variable{Name: v.Name, Required: v.Required})
	}
	return out
}

// TemplatesCreate implements gen.StrictServerInterface.
func (s *Server) TemplatesCreate(ctx context.Context, req gen.TemplatesCreateRequestObject) (gen.TemplatesCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	in := domain.NewTemplateInput{
		Key: req.Body.Key, Description: req.Body.Description, Subject: req.Body.Subject, Text: req.Body.Text, HTML: req.Body.Html,
	}
	if req.Body.Variables != nil {
		in.Variables = variablesIn(*req.Body.Variables)
	}
	t, err := s.d.CreateTemplate.Execute(ctx, commands.CreateTemplate{Input: in, Principal: p})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Template(t)
	if err != nil {
		return nil, err
	}
	return gen.TemplatesCreate201JSONResponse{
		Body:    body,
		Headers: gen.TemplatesCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// TemplatesUpdate implements gen.StrictServerInterface.
func (s *Server) TemplatesUpdate(ctx context.Context, req gen.TemplatesUpdateRequestObject) (gen.TemplatesUpdateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	in := domain.UpdateTemplateInput{
		Description: req.Body.Description, Subject: req.Body.Subject, Text: req.Body.Text, HTML: req.Body.Html,
	}
	if req.Body.Variables != nil {
		vars := variablesIn(*req.Body.Variables)
		in.Variables = &vars
	}
	t, err := s.d.UpdateTemplate.Execute(ctx, commands.UpdateTemplate{ID: req.Id.String(), Input: in, Principal: p})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Template(t)
	if err != nil {
		return nil, err
	}
	return gen.TemplatesUpdate200JSONResponse{
		Body:    body,
		Headers: gen.TemplatesUpdate200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// TemplatesDelete implements gen.StrictServerInterface.
func (s *Server) TemplatesDelete(ctx context.Context, req gen.TemplatesDeleteRequestObject) (gen.TemplatesDeleteResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.d.DeleteTemplate.Execute(ctx, commands.DeleteTemplate{ID: req.Id.String(), Principal: p}); err != nil {
		return nil, err
	}
	return gen.TemplatesDelete204Response{
		Headers: gen.TemplatesDelete204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// TemplatesGet implements gen.StrictServerInterface.
func (s *Server) TemplatesGet(ctx context.Context, req gen.TemplatesGetRequestObject) (gen.TemplatesGetResponseObject, error) {
	t, err := s.d.GetTemplate.Execute(ctx, queries.GetTemplate{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Template(t)
	if err != nil {
		return nil, err
	}
	return gen.TemplatesGet200JSONResponse{
		Body:    body,
		Headers: gen.TemplatesGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// TemplatesList implements gen.StrictServerInterface.
func (s *Server) TemplatesList(ctx context.Context, req gen.TemplatesListRequestObject) (gen.TemplatesListResponseObject, error) {
	q := queries.ListTemplates{}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	res, err := s.d.ListTemplates.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.Template, 0, len(res.Items))
	for _, t := range res.Items {
		item, err := apimap.Template(t)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.TemplatePage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.TemplatesList200JSONResponse{
		Body:    page,
		Headers: gen.TemplatesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}
