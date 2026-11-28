package httpapi

import (
	"context"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// SenderRulesCreate implements gen.StrictServerInterface.
func (s *Server) SenderRulesCreate(ctx context.Context, req gen.SenderRulesCreateRequestObject) (gen.SenderRulesCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	r, err := s.d.CreateSenderRule.Execute(ctx, commands.CreateSenderRule{
		Input:     domain.NewSenderRuleInput{App: req.Body.App, Kind: string(req.Body.Kind), Value: req.Body.Value},
		Principal: p,
	})
	if err != nil {
		return nil, err
	}
	body, err := apimap.SenderRule(r)
	if err != nil {
		return nil, err
	}
	return gen.SenderRulesCreate201JSONResponse{
		Body:    body,
		Headers: gen.SenderRulesCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// SenderRulesDelete implements gen.StrictServerInterface.
func (s *Server) SenderRulesDelete(ctx context.Context, req gen.SenderRulesDeleteRequestObject) (gen.SenderRulesDeleteResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.d.DeleteSenderRule.Execute(ctx, commands.DeleteSenderRule{ID: req.Id.String(), Principal: p}); err != nil {
		return nil, err
	}
	return gen.SenderRulesDelete204Response{
		Headers: gen.SenderRulesDelete204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// SenderRulesList implements gen.StrictServerInterface.
func (s *Server) SenderRulesList(ctx context.Context, req gen.SenderRulesListRequestObject) (gen.SenderRulesListResponseObject, error) {
	q := queries.ListSenderRules{}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	if req.Params.App != nil {
		q.App = *req.Params.App
	}
	res, err := s.d.ListSenderRules.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.SenderRule, 0, len(res.Items))
	for _, r := range res.Items {
		item, err := apimap.SenderRule(r)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.SenderRulePage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.SenderRulesList200JSONResponse{
		Body:    page,
		Headers: gen.SenderRulesList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}
