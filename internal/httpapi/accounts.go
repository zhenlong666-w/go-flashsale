package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"flashsale/internal/accounts"
	"github.com/gin-gonic/gin"
)

type AccountConfig struct {
	Service *accounts.Service
	Address KeyedRateLimiter
	Login   KeyedRateLimiter
}

type accountAPI struct {
	AccountConfig
	visitor *VisitorSessions
	cookie  string
}

func newAccountAPI(v *VisitorSessions, config AccountConfig) *accountAPI {
	name := "flashsale_account"
	if v.secure {
		name = "__Host-" + name
	}
	return &accountAPI{AccountConfig: config, visitor: v, cookie: name}
}

func (a *accountAPI) register(r *gin.RouterGroup) {
	allowed := func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if a.visitor.sameOrigin(c) {
			c.Next()
		}
	}
	limit := limitVisitor(a.Address, addressRateKey, "auth_rate_limited")
	writes := r.Group("/auth", allowed)
	writes.POST("/register/user", limit, a.signup(accounts.RoleUser))
	writes.POST("/register/merchant", limit, a.signup(accounts.RoleMerchant))
	writes.POST("/login", limit, a.login)
	writes.POST("/logout", a.logout)
	r.GET("/merchant/profile", a.merchant)
}

func (a *accountAPI) token(r *http.Request) (string, bool) {
	cookies := r.CookiesNamed(a.cookie)
	if len(cookies) == 1 {
		return cookies[0].Value, true
	}
	return "", len(cookies) != 0
}

func (a *accountAPI) setCookie(c *gin.Context, token string) {
	expires, maxAge := time.Now().Add(accounts.Lifetime), int(accounts.Lifetime.Seconds())
	if token == "" {
		expires, maxAge = time.Unix(1, 0), -1
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: a.cookie, Value: token, Path: "/", HttpOnly: true, Secure: a.visitor.secure,
		SameSite: http.SameSiteLaxMode, Expires: expires, MaxAge: maxAge,
	})
}

func (a *accountAPI) current(c *gin.Context, token string) (accounts.Account, error) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	return a.Service.Current(ctx, token)
}

func (a *accountAPI) bootstrap(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !a.visitor.sameOrigin(c) {
		return
	}
	if token, present := a.token(c.Request); present {
		account, err := a.current(c, token)
		if err == nil {
			c.JSON(http.StatusOK, gin.H{"mode": account.Role, "scope": strconv.FormatUint(account.BuyerID(), 16), "account": account, "accounts_enabled": true})
			return
		}
		if !errors.Is(err, accounts.ErrSession) {
			accountError(c, err)
			return
		}
		a.setCookie(c, "")
	}
	a.visitor.bootstrapVisitor(c, true)
}

// Optional UI fence: a stale tab cannot act with a different browser identity.
// This is not authentication; the identity always comes from the verified cookie.
func matchesStorefrontScope(c *gin.Context, buyer uint64) bool {
	if expected := c.GetHeader("X-Storefront-Scope"); expected != "" && expected != strconv.FormatUint(buyer, 16) {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "account_scope_changed"})
		return false
	}
	return true
}

func (a *accountAPI) requireBuyer(write bool) gin.HandlerFunc {
	guest := a.visitor.require(write)
	return func(c *gin.Context) {
		token, present := a.token(c.Request)
		if !present {
			guest(c)
			return
		}
		c.Header("Cache-Control", "no-store")
		if write && !a.visitor.sameOrigin(c) {
			return
		}
		account, err := a.current(c, token)
		if err != nil {
			accountError(c, err)
			return
		}
		if !matchesStorefrontScope(c, account.BuyerID()) {
			return
		}
		if account.Role != accounts.RoleUser {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "buyer_role_required"})
			return
		}
		c.Set(visitorBuyerKey, account.BuyerID())
		c.Next()
	}
}

func (a *accountAPI) merchant(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	token, _ := a.token(c.Request)
	account, err := a.current(c, token)
	if err != nil {
		accountError(c, err)
		return
	}
	if !matchesStorefrontScope(c, account.BuyerID()) {
		return
	}
	if account.Role != accounts.RoleMerchant {
		fail(c, http.StatusForbidden, "merchant_role_required")
		return
	}
	c.JSON(http.StatusOK, account)
}

func accountBody(c *gin.Context, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err == nil && errors.Is(decoder.Decode(new(any)), io.EOF) {
		return true
	}
	fail(c, http.StatusBadRequest, "invalid_account_details")
	return false
}

func (a *accountAPI) signup(role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username  string `json:"username"`
			Password  string `json:"password"`
			StoreName string `json:"store_name"`
		}
		if !accountBody(c, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		if err := a.Service.Register(ctx, role, req.Username, req.Password, req.StoreName); err != nil {
			accountError(c, err)
			return
		}
		c.JSON(http.StatusCreated, gin.H{"status": "registered"})
	}
}

func (a *accountAPI) login(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !accountBody(c, &req) {
		return
	}
	name, ok := accounts.Username(req.Username)
	if !ok {
		accountError(c, accounts.ErrLogin)
		return
	}
	if a.Login != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 150*time.Millisecond)
		delay, err := a.Login.RetryAfter(ctx, name)
		cancel()
		if err != nil {
			rejectQuota(c, http.StatusServiceUnavailable, "visitor_guard_unavailable", time.Second)
			return
		}
		if delay > 0 {
			rejectQuota(c, http.StatusTooManyRequests, "auth_rate_limited", delay)
			return
		}
	}
	previous, _ := a.token(c.Request)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	account, token, err := a.Service.Login(ctx, name, req.Password, previous)
	if err != nil {
		accountError(c, err)
		return
	}
	a.setCookie(c, token)
	c.JSON(http.StatusOK, account)
}

func (a *accountAPI) logout(c *gin.Context) {
	token, _ := a.token(c.Request)
	if token != "" && c.GetHeader("X-Storefront-Scope") != "" {
		account, err := a.current(c, token)
		if err != nil && !errors.Is(err, accounts.ErrSession) {
			accountError(c, err)
			return
		}
		if err == nil && !matchesStorefrontScope(c, account.BuyerID()) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if err := a.Service.Logout(ctx, token); err != nil {
		accountError(c, err)
		return
	}
	a.setCookie(c, "")
	c.JSON(http.StatusOK, gin.H{"status": "signed_out"})
}

func accountError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, accounts.ErrInvalid):
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid_account_details"})
	case errors.Is(err, accounts.ErrTaken):
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": "username_unavailable"})
	case errors.Is(err, accounts.ErrLogin):
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid_credentials"})
	case errors.Is(err, accounts.ErrSession):
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "account_session_required"})
	case errors.Is(err, accounts.ErrBusy):
		rejectQuota(c, http.StatusTooManyRequests, "auth_busy", time.Second)
	default:
		// Never write SQL arguments (including credentials or session data) into request logs.
		rejectQuota(c, http.StatusServiceUnavailable, "account_service_unavailable", time.Second)
	}
}
