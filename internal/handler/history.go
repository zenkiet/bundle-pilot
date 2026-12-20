package handler

import (
	"context"
	"errors"
	"io/fs"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
)

func (rt *Router) ListHistory(_ context.Context, req *gatewayv1.ListHistoryRequest) (*gatewayv1.ListHistoryResponse, error) {
	revs, err := rt.cat.History()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}
	limit := int(req.Limit)
	if limit > 0 && limit < len(revs) {
		revs = revs[:limit]
	}
	out := &gatewayv1.ListHistoryResponse{}
	for _, r := range revs {
		rev := &gatewayv1.Revision{Id: r.ID, At: timestamppb.New(r.At), By: r.By, Note: r.Note}
		if req.Configs {
			rev.Config = r.Config
		}
		out.Revisions = append(out.Revisions, rev)
	}
	return out, nil
}

func (rt *Router) GetRevision(_ context.Context, req *gatewayv1.GetRevisionRequest) (*gatewayv1.GetRevisionResponse, error) {
	pb, err := rt.cat.Revision(req.Id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, connect.Errorf(connect.CodeNotFound, "no revision %q", req.Id)
	case err != nil:
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}
	return &gatewayv1.GetRevisionResponse{Config: pb}, nil
}
