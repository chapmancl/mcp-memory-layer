package auth

import (
	"context"
	"log"
	"net/http"
	"strings"

	"gomcp/mongo"

	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// contextKey is an unexported type for context keys in this package.
type contextKey struct{}

// Token holds the parsed claims from a verified bearer JWT.
type Token struct {
	ClientID  string
	AgentName string
	Scopes    []string
	// Raw holds the full claims map for forward-compatibility.
	Raw map[string]any
}

// HasScope returns true if the token contains the given scope string.
func (t *Token) HasScope(scope string) bool {
	if t == nil {
		return false
	}
	for _, s := range t.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// TokenFromContext retrieves a Token from the context, or nil if absent.
func TokenFromContext(ctx context.Context) *Token {
	t, _ := ctx.Value(contextKey{}).(*Token)
	return t
}

// verifyBearer performs the full per-agent JWT verification:
//  1. Parse the JWT header (unverified) to read api_key.
//  2. Look up the agent_identities document in MongoDB by api_key.
//  3. Base64-decode pvk → use as HMAC-SHA256 secret.
//  4. Verify signature and check revoked flag.
//
// Returns a populated Token on success, nil on any failure.
func verifyBearer(ctx context.Context, mc *mongo.MongoClient, authHeader string) *Token {
	if authHeader == "" {
		log.Println("[auth] verifyBearer: no Authorization header")
		return nil
	}
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		log.Println("[auth] verifyBearer: malformed Authorization header")
		return nil
	}
	raw := parts[1]

	// Step 1: parse header without verification to extract api_key.
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	unverifiedClaims := jwt.MapClaims{}
	tok, _, err := parser.ParseUnverified(raw, unverifiedClaims)
	if err != nil || tok == nil {
		log.Printf("[auth] verifyBearer: JWT parse failed: %v", err)
		return nil
	}
	header := tok.Header
	apiKey, _ := header["api_key"].(string)
	if apiKey == "" {
		log.Println("[auth] verifyBearer: no api_key in JWT header")
		return nil
	}

	// Step 2: fetch agent_identity from MongoDB.
	agentDoc, err := mc.FindOneDocument(ctx, "mcp_config", "agent_identities",
		bson.D{{Key: "agent_key", Value: apiKey}})
	if err != nil || agentDoc == nil {
		log.Printf("[auth] verifyBearer: agent_identities lookup failed for api_key=%q: %v", apiKey, err)
		return nil
	}

	// Step 3: pvk is the HMAC secret. Python's PyJWT uses the string directly
	// as the signing key, so we use the raw bytes of the stored string.
	pvk, _ := agentDoc["pvk"].(string)
	if pvk == "" {
		log.Printf("[auth] verifyBearer: empty pvk for api_key=%q", apiKey)
		return nil
	}
	secret := []byte(pvk)

	// Step 4: verify signature with the agent's secret.
	verifiedClaims := jwt.MapClaims{}
	_, err = jwt.NewParser().ParseWithClaims(raw, verifiedClaims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, jwt.ErrSignatureInvalid
		}
		return secret, nil
	})
	if err != nil {
		log.Printf("[auth] verifyBearer: signature verification failed for api_key=%q: %v", apiKey, err)
		return nil
	}

	// Check revoked flag.
	if revoked, _ := verifiedClaims["revoked"].(bool); revoked {
		return nil
	}

	result := &Token{ClientID: apiKey, Raw: map[string]any(verifiedClaims)}

	// Extract agent_name from the agent document.
	if name, ok := agentDoc["agent_name"].(string); ok {
		result.AgentName = name
	}

	// Extract scopes from the agent document (authoritative source).
	if scopeRaw, ok := agentDoc["scope"]; ok {
		switch v := scopeRaw.(type) {
		case bson.A:
			for _, s := range v {
				if str, ok := s.(string); ok {
					result.Scopes = append(result.Scopes, str)
				}
			}
		case []any:
			for _, s := range v {
				if str, ok := s.(string); ok {
					result.Scopes = append(result.Scopes, str)
				}
			}
		case string:
			result.Scopes = strings.Fields(v)
		}
	}

	return result
}

// MCPContextFunc is passed to server.WithHTTPContextFunc on the StreamableHTTPServer.
// It performs full per-agent verification (same as RequireAuth) so that scope
// checks in tool handlers see the authoritative scopes from agent_identities.
func MCPContextFunc(mc *mongo.MongoClient) func(ctx context.Context, r *http.Request) context.Context {
	return func(ctx context.Context, r *http.Request) context.Context {
		tok := verifyBearer(ctx, mc, r.Header.Get("Authorization"))
		if tok == nil {
			return ctx
		}
		return context.WithValue(ctx, contextKey{}, tok)
	}
}

// RequireAuth is net/http middleware for REST routes.
// Performs full per-agent MongoDB pvk verification. Returns 401 on failure.
func RequireAuth(mc *mongo.MongoClient, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := verifyBearer(r.Context(), mc, r.Header.Get("Authorization"))
		if tok == nil {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), contextKey{}, tok)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireScope wraps RequireAuth and additionally enforces that the token
// contains the given scope. Returns 403 if the scope is missing.
func RequireScope(mc *mongo.MongoClient, scope string, next http.Handler) http.Handler {
	return RequireAuth(mc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := TokenFromContext(r.Context())
		if !tok.HasScope(scope) {
			http.Error(w, `{"error":"forbidden","detail":"missing scope `+scope+`"}`, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}
