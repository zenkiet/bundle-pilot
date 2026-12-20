package handler

import (
	"context"
	"errors"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/zenkiet/bundle-pilot/internal/domain"
	"github.com/zenkiet/bundle-pilot/internal/gen/configv1"
	"github.com/zenkiet/bundle-pilot/internal/gen/gatewayv1"
)

var errNoToken = errors.New("no such token")

func (rt *Router) ListTokens(context.Context, *gatewayv1.ListTokensRequest) (*gatewayv1.ListTokensResponse, error) {
	out := &gatewayv1.ListTokensResponse{}
	used := rt.cat.TokensUsed()
	for _, t := range rt.cat.Current().Config.Tokens {
		tok := &gatewayv1.Token{Name: t.Name, Scope: t.Scope}
		if !t.Created.IsZero() {
			tok.Created = timestamppb.New(t.Created)
		}
		if !t.Expires.IsZero() {
			tok.ExpiresAt = timestamppb.New(t.Expires)
		}
		at := used[t.Name]
		if !at.IsZero() && !at.Before(t.Created.Truncate(time.Hour)) {
			tok.LastUsed = timestamppb.New(at)
		}
		out.Tokens = append(out.Tokens, tok)
	}
	return out, nil
}

func (rt *Router) CreateToken(ctx context.Context, req *gatewayv1.CreateTokenRequest) (*gatewayv1.CreateTokenResponse, error) {
	if rt.cat.Current().Config.Auth.Hash == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			"set an admin password first: until then the admin API is open to anyone")
	}
	c := from(ctx)
	secret, hash := domain.NewToken()
	token := &configv1.Token{
		Name:    req.Name,
		Scope:   req.Scope,
		Sha256:  hash,
		Created: time.Now().UTC().Format(time.RFC3339),
	}
	if req.ExpiresAt != nil {
		exp := req.ExpiresAt.AsTime()
		if !exp.After(time.Now()) {
			return nil, connect.NewError(connect.CodeInvalidArgument, "expiresAt has passed")
		}
		token.Expires = exp.UTC().Format(time.RFC3339)
	}
	_, err := rt.cat.UpdateConfig(c.who, "", func(cur *configv1.Config) (*configv1.Config, error) {
		cur.Tokens = append(cur.Tokens, token)
		return cur, nil
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	rt.log.Info("token created", "name", token.Name, "scope", token.Scope, "by", c.who, "remote", c.ip)
	rt.cat.Record(domain.Event{Kind: "token_create", By: c.who, Token: token.Name})
	return &gatewayv1.CreateTokenResponse{Token: secret}, nil
}

func (rt *Router) DeleteToken(ctx context.Context, req *gatewayv1.DeleteTokenRequest) (*gatewayv1.DeleteTokenResponse, error) {
	name, c := req.Name, from(ctx)
	_, err := rt.cat.UpdateConfig(c.who, "", func(cur *configv1.Config) (*configv1.Config, error) {
		before := len(cur.Tokens)
		cur.Tokens = slices.DeleteFunc(cur.Tokens, func(t *configv1.Token) bool { return t.Name == name })
		if len(cur.Tokens) == before {
			return nil, errNoToken
		}
		return cur, nil
	})
	switch {
	case errors.Is(err, errNoToken):
		return nil, connect.Errorf(connect.CodeNotFound, "no token %q", name)
	case err != nil:
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	rt.log.Info("token revoked", "name", name, "by", c.who, "remote", c.ip)
	rt.cat.Record(domain.Event{Kind: "token_delete", By: c.who, Token: name})
	return &gatewayv1.DeleteTokenResponse{}, nil
}
