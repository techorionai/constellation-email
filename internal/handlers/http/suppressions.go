package httpapi

import (
	"context"

	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/app/queries"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/handlers/apimap"
	"github.com/techorionai/constellation-email/internal/handlers/http/gen"
)

// SuppressionsCreate implements gen.StrictServerInterface.
func (s *Server) SuppressionsCreate(ctx context.Context, req gen.SuppressionsCreateRequestObject) (gen.SuppressionsCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	sup, err := s.d.CreateSuppression.Execute(ctx, commands.CreateSuppression{
		Input:     domain.NewSuppressionInput{Address: req.Body.Address},
		Principal: p,
	})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Suppression(sup)
	if err != nil {
		return nil, err
	}
	return gen.SuppressionsCreate201JSONResponse{
		Body:    body,
		Headers: gen.SuppressionsCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// SuppressionsDelete implements gen.StrictServerInterface.
func (s *Server) SuppressionsDelete(ctx context.Context, req gen.SuppressionsDeleteRequestObject) (gen.SuppressionsDeleteResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.d.DeleteSuppression.Execute(ctx, commands.DeleteSuppression{ID: req.Id.String(), Principal: p}); err != nil {
		return nil, err
	}
	return gen.SuppressionsDelete204Response{
		Headers: gen.SuppressionsDelete204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// SuppressionsLookup implements gen.StrictServerInterface.
func (s *Server) SuppressionsLookup(ctx context.Context, req gen.SuppressionsLookupRequestObject) (gen.SuppressionsLookupResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody
	}
	sup, err := s.d.LookupSuppression.Execute(ctx, queries.LookupSuppression{Address: req.Body.Address})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Suppression(sup)
	if err != nil {
		return nil, err
	}
	return gen.SuppressionsLookup200JSONResponse{
		Body:    body,
		Headers: gen.SuppressionsLookup200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// SuppressionsList implements gen.StrictServerInterface.
func (s *Server) SuppressionsList(ctx context.Context, req gen.SuppressionsListRequestObject) (gen.SuppressionsListResponseObject, error) {
	q := queries.ListSuppressions{}
	if req.Params.PageSize != nil {
		size := int(*req.Params.PageSize)
		q.PageSize = &size
	}
	if req.Params.PageToken != nil {
		q.PageToken = *req.Params.PageToken
	}
	if req.Params.Reason != nil {
		q.Reason = string(*req.Params.Reason)
	}
	res, err := s.d.ListSuppressions.Execute(ctx, q)
	if err != nil {
		return nil, err
	}
	items := make([]gen.Suppression, 0, len(res.Items))
	for _, sup := range res.Items {
		item, err := apimap.Suppression(sup)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.SuppressionPage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.SuppressionsList200JSONResponse{
		Body:    page,
		Headers: gen.SuppressionsList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}
