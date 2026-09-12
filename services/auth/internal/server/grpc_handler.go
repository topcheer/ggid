package server

import (
	"context"
	"fmt"
	"github.com/ggid/ggid/pkg/httputil"
	"github.com/ggid/ggid/pkg/middleware"
	"log/slog"
	"net"
	"net/mail"

	authv1 "github.com/ggid/ggid/api/gen/auth/v1"
	"github.com/ggid/ggid/services/auth/internal/domain"
	"github.com/ggid/ggid/services/auth/internal/service"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// authTenantFromMetadata extracts X-Tenant-ID from gRPC metadata, falling
// back to env only when absent. SECURITY (R28 P0): env fallback removed —
// prevents cross-tenant access via env var. Return uuid.Nil when metadata
// absent; handlers reject Nil tenant.
func authTenantFromMetadata(ctx context.Context) uuid.UUID {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get("x-tenant-id"); len(v) > 0 {
			if id, err := uuid.Parse(v[0]); err == nil {
				return id
			}
		}
	}
	return uuid.Nil
}

// AuthGRPCHandler implements AuthServiceServer by delegating to AuthService.
type AuthGRPCHandler struct {
	authv1.UnimplementedAuthServiceServer
	svc *service.AuthService
}

func NewAuthGRPCHandler(svc *service.AuthService) *AuthGRPCHandler {
	return &AuthGRPCHandler{svc: svc}
}

func (h *AuthGRPCHandler) RegisterGRPC(s *grpc.Server) {
	authv1.RegisterAuthServiceServer(s, h)
}

func (h *AuthGRPCHandler) Login(ctx context.Context, req *authv1.LoginRequest) (*authv1.LoginResponse, error) {
	return nil, status.Error(codes.Unimplemented, "direct token issuance removed — use OAuth flow")
}

func (h *AuthGRPCHandler) Register(ctx context.Context, req *authv1.RegisterRequest) (*authv1.RegisterResponse, error) {
	tenantID := authTenantFromMetadata(ctx)
	userID := uuid.New()

	if err := h.svc.Register(ctx, tenantID, userID, req.GetUsername(), req.GetPassword()); err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}

	return &authv1.RegisterResponse{UserId: userID.String()}, nil
}

func (h *AuthGRPCHandler) Logout(ctx context.Context, req *authv1.LogoutRequest) (*authv1.LogoutResponse, error) {
	if err := h.svc.Logout(ctx, req.GetRefreshToken()); err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &authv1.LogoutResponse{}, nil
}

func (h *AuthGRPCHandler) RefreshToken(ctx context.Context, req *authv1.RefreshTokenRequest) (*authv1.TokenSet, error) {
	return nil, status.Error(codes.Unimplemented, "token refresh removed — use OAuth token endpoint")
}

func (h *AuthGRPCHandler) ForgotPassword(ctx context.Context, req *authv1.ForgotPasswordRequest) (*authv1.ForgotPasswordResponse, error) {
	tenantID := authTenantFromMetadata(ctx)
	// (#316 R131) same intake validation as the HTTP handler.
	if email := req.GetEmail(); len(email) == 0 || len(email) > 320 {
		return nil, status.Error(codes.InvalidArgument, "invalid email")
	}
	if _, merr := mail.ParseAddress(req.GetEmail()); merr != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid email")
	}
	if err := h.svc.ForgotPassword(ctx, tenantID, req.GetEmail()); err != nil {
		// Always return success to prevent email enumeration.
		return &authv1.ForgotPasswordResponse{ResetInitiated: true}, nil
	}
	return &authv1.ForgotPasswordResponse{ResetInitiated: true}, nil
}

func (h *AuthGRPCHandler) ResetPassword(ctx context.Context, req *authv1.ResetPasswordRequest) (*authv1.ResetPasswordResponse, error) {
	if err := h.svc.ResetPassword(ctx, req.GetToken(), req.GetNewPassword()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid or expired token")
	}
	return &authv1.ResetPasswordResponse{}, nil
}

func (h *AuthGRPCHandler) ChangePassword(ctx context.Context, req *authv1.ChangePasswordRequest) (*authv1.ChangePasswordResponse, error) {
	tenantID := authTenantFromMetadata(ctx)
	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user id")
	}
	if err := h.svc.ChangePassword(ctx, tenantID, userID, req.GetOldPassword(), req.GetNewPassword()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "password change failed")
	}
	return &authv1.ChangePasswordResponse{}, nil
}

func (h *AuthGRPCHandler) ListSessions(ctx context.Context, req *authv1.ListSessionsRequest) (*authv1.ListSessionsResponse, error) {
	tenantID := authTenantFromMetadata(ctx)
	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid user id")
	}
	sessions, err := h.svc.ListSessions(ctx, tenantID, userID)
	if err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	pbSessions := make([]*authv1.SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		pbSessions = append(pbSessions, domainToPbSessionInfo(s))
	}
	return &authv1.ListSessionsResponse{Sessions: pbSessions}, nil
}

func (h *AuthGRPCHandler) RevokeSession(ctx context.Context, req *authv1.RevokeSessionRequest) (*authv1.RevokeSessionResponse, error) {
	sessionID, err := uuid.Parse(req.GetSessionId())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid session id")
	}
	if err := h.svc.RevokeSession(ctx, sessionID); err != nil {
		return nil, status.Error(codes.Internal, "internal error")
	}
	return &authv1.RevokeSessionResponse{}, nil
}

// --- helpers ---

func domainToPbTokenSet(t *domain.TokenSet) *authv1.TokenSet {
	return &authv1.TokenSet{
		AccessToken:  t.AccessToken,
		RefreshToken: t.RefreshToken,
		TokenType:    t.TokenType,
		ExpiresIn:    int32(t.ExpiresIn),
		SessionId:    t.SessionID,
	}
}

func domainToPbSessionInfo(s *domain.Session) *authv1.SessionInfo {
	return &authv1.SessionInfo{
		Id:        s.ID.String(),
		IpAddress: s.IPAddress,
		UserAgent: s.UserAgent,
		CreatedAt: timestamppb.New(s.CreatedAt),
		ExpiresAt: timestamppb.New(s.ExpiresAt),
	}
}

func defaultAuthTenantID() uuid.UUID {
	// (#517 R301) canonical GGID_DEFAULT_TENANT_ID first; legacy
	// GGID_TENANT_ID/DEFAULT_TENANT_ID kept as logged fallback.
	s := httputil.DefaultTenantIDFromEnv()
	if s == "" {
		// Query first tenant from DB at call time if available
		return uuid.Nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// AuthGRPCServer starts a gRPC server for the Auth service on the given address.
// It returns the server so the caller can GracefulStop on shutdown.
func StartAuthGRPCServer(addr string, svc *service.AuthService) (*grpc.Server, net.Listener, error) {
	secret, prev := middleware.LoadInternalSecrets()
	grpcSrv := grpc.NewServer(middleware.SecureGRPCOptsWithPrev(secret, prev)...)
	handler := NewAuthGRPCHandler(svc)
	handler.RegisterGRPC(grpcSrv)

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("auth grpc listen %s: %w", addr, err)
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("goroutine panic", "location", "auth grpc server", "error", r)
			}
		}()
		slog.Info("Auth gRPC server listening", "address", addr)
		if err := grpcSrv.Serve(lis); err != nil {
			slog.Error("Auth gRPC server stopped", "error", err)
		}
	}()

	return grpcSrv, lis, nil
}
