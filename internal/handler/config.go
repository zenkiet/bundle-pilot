package handler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/configv1"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
)

var (
	errNoConfig = errors.New("config is required")
	errStale    = errors.New("config changed since it was read: reload it")
)

func (rt *Router) GetConfig(context.Context, *gatewayv1.GetConfigRequest) (*gatewayv1.GetConfigResponse, error) {
	pb, err := rt.cat.Config()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}
	return &gatewayv1.GetConfigResponse{Config: domain.Redacted(pb), Etag: domain.ETag(pb)}, nil
}

func (rt *Router) CheckConfig(_ context.Context, req *gatewayv1.CheckConfigRequest) (*gatewayv1.CheckConfigResponse, error) {
	if req.Config == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errNoConfig.Error())
	}
	out := &gatewayv1.CheckConfigResponse{}
	if snap, err := rt.preview(req.Config); err != nil {
		out.Error = err.Error()
	} else {
		out.Issues = issues(snap.Issues)
	}
	return out, nil
}

func (rt *Router) UpdateConfig(ctx context.Context, req *gatewayv1.UpdateConfigRequest) (*gatewayv1.UpdateConfigResponse, error) {
	pb, etag, note := req.Config, req.Etag, strings.TrimSpace(req.Note)
	if pb == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errNoConfig.Error())
	}
	if utf8.RuneCountInString(note) > 200 || strings.ContainsFunc(note, unicode.IsControl) {
		return nil, connect.NewError(connect.CodeInvalidArgument, "note: one line of at most 200 characters")
	}
	c := from(ctx)
	rev, err := rt.cat.UpdateConfig(c.who, note, func(cur *configv1.Config) (*configv1.Config, error) {
		if etag != "" && etag != domain.ETag(cur) {
			return nil, errStale
		}
		domain.KeepStored(pb, cur)
		return pb, nil
	})
	switch {
	case errors.Is(err, errStale):
		return nil, connect.NewError(connect.CodeAborted, err.Error())
	case err != nil:
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	rt.log.Info("config saved", "by", c.who, "remote", c.ip)
	rt.cat.Record(domain.Event{Kind: "config", By: c.who, Revision: rev, Note: note})
	return &gatewayv1.UpdateConfigResponse{Etag: domain.ETag(pb), Issues: issues(rt.cat.Current().Issues)}, nil
}

const maxListed = 20

func (rt *Router) CheckSource(ctx context.Context, req *gatewayv1.CheckSourceRequest) (*gatewayv1.CheckSourceResponse, error) {
	cur, err := rt.cat.Config()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}
	pb := &configv1.Config{Source: req.Source}
	domain.KeepStored(pb, cur)
	c, err := domain.ParseConfig(pb)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	zips, ignored, wouldRemove, err := rt.cat.CheckSource(ctx, c.Source)
	slices.SortFunc(zips, rt.cat.Current().Config.NewestFirst)
	out := &gatewayv1.CheckSourceResponse{
		Zips:        int64(len(zips)),
		Versions:    zips[:min(len(zips), maxListed)],
		WouldRemove: wouldRemove,
		Ignored:     ignored[:min(len(ignored), maxListed)],
	}
	if err != nil {
		out.Error = err.Error()
	}
	return out, nil
}

// preview is what saving pb would serve, under the loaded bundles.
func (rt *Router) preview(pb *configv1.Config) (*domain.Snapshot, error) {
	cur, err := rt.cat.Config()
	if err != nil {
		return nil, err
	}
	domain.KeepStored(pb, cur)
	c, err := domain.ParseConfig(pb)
	if err != nil {
		return nil, err
	}
	snap := rt.cat.Current()
	return domain.NewSnapshot(domain.Inventory{Bundles: snap.Bundles(), Config: c}, time.Now(), snap.Default.Version), nil
}

func (rt *Router) Decide(_ context.Context, req *gatewayv1.DecideRequest) (*gatewayv1.DecideResponse, error) {
	raw, err := protojson.Marshal(req.GetFacts())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	facts, err := domain.ParseFacts(raw)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "facts: "+err.Error())
	}
	snap := rt.cat.Current()
	if req.Config != nil {
		if snap, err = rt.preview(req.Config); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	}
	b, via, why, match, err := snap.Explain(facts, time.Now())
	out := &gatewayv1.DecideResponse{Via: via}
	for _, s := range why {
		out.Why = append(out.Why, &gatewayv1.Skip{
			Rule:    s.Rule,
			Reason:  s.Reason,
			Fact:    s.Fact,
			Value:   s.Value,
			Bucket:  int32(s.Bucket),
			Percent: int32(s.Percent),
		})
	}
	for _, m := range match {
		out.Match = append(out.Match, &gatewayv1.Match{
			Fact:    m.Fact,
			Value:   m.Value,
			Bucket:  int32(m.Bucket),
			Percent: int32(m.Percent),
		})
	}
	if err != nil {
		out.Error = err.Error()
	} else {
		out.Bundle = b.Version
	}
	return out, nil
}
