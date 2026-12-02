package server

import "context"

type userCtxKey struct{}

func withUser(ctx context.Context, user map[string]any) context.Context {
	return context.WithValue(ctx, userCtxKey{}, user)
}

func userFromCtx(ctx context.Context) map[string]any {
	user, _ := ctx.Value(userCtxKey{}).(map[string]any)
	return user
}
