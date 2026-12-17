package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	guestNamespace  uint64 = 1 << 63
	visitorLifetime        = 7 * 24 * time.Hour
	visitorBuyerKey        = "visitorBuyerID"
)

// VisitorSessions holds verification settings, not a process-local session store.
// All instances of one deployment must use the same origin and signing key.
type VisitorSessions struct {
	origin     string
	cookieName string
	secure     bool
	key        [32]byte
}

func NewVisitorSessions(origin, hexKey string) (*VisitorSessions, error) {
	u, err := url.Parse(origin)
	if err != nil || origin != u.Scheme+"://"+u.Host || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#") || u.Host != strings.ToLower(u.Host) {
		return nil, errors.New("STOREFRONT_PUBLIC_ORIGIN must be a lowercase origin without a trailing slash, path or query")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil, errors.New("visitor mode requires an HTTPS origin; HTTP is only for loopback rehearsal")
	}
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		return nil, errors.New("omit the default port from STOREFRONT_PUBLIC_ORIGIN")
	}
	raw, err := hex.DecodeString(hexKey)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("FLASHSALE_SESSION_KEY must contain 32 random bytes encoded as 64 hex digits")
	}
	v := &VisitorSessions{origin: origin, secure: u.Scheme == "https", cookieName: "flashsale_visitor"}
	copy(v.key[:], raw)
	if v.secure {
		v.cookieName = "__Host-" + v.cookieName
	}
	return v, nil
}

func (v *VisitorSessions) mac(data []byte) []byte {
	mac := hmac.New(sha256.New, v.key[:])
	_, _ = mac.Write([]byte("flashsale/visitor/v1\x00"))
	_, _ = mac.Write([]byte(v.origin))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

var tokenEncoding = base64.RawURLEncoding.Strict()

func (v *VisitorSessions) encode(buyerID uint64, expires time.Time) string {
	var data [16]byte
	binary.BigEndian.PutUint64(data[:8], buyerID)
	binary.BigEndian.PutUint64(data[8:], uint64(expires.Unix()))
	return tokenEncoding.EncodeToString(append(data[:], v.mac(data[:])...))
}

func (v *VisitorSessions) decode(token string, now time.Time) uint64 {
	if len(token) != tokenEncoding.EncodedLen(16+sha256.Size) {
		return 0
	}
	data, err := tokenEncoding.DecodeString(token)
	if err != nil || len(data) != 16+sha256.Size || !hmac.Equal(data[16:], v.mac(data[:16])) {
		return 0
	}
	buyer := binary.BigEndian.Uint64(data[:8])
	expires := int64(binary.BigEndian.Uint64(data[8:16]))
	if buyer&guestNamespace == 0 || expires <= now.Unix() {
		return 0
	}
	return buyer
}

func (v *VisitorSessions) current(req *http.Request, now time.Time) uint64 {
	// A host-only cookie should be unique. Reject ambiguous duplicate cookies.
	cookies := req.CookiesNamed(v.cookieName)
	if len(cookies) != 1 {
		return 0
	}
	return v.decode(cookies[0].Value, now)
}

func (v *VisitorSessions) sameOrigin(c *gin.Context) bool {
	origin := c.Request.Header.Values("Origin")
	if len(origin) != 1 || origin[0] != v.origin {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "origin_not_allowed"})
		return false
	}
	return true
}

func (v *VisitorSessions) bootstrap(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if v == nil {
		c.JSON(http.StatusOK, gin.H{"mode": "local"})
		return
	}
	if !v.sameOrigin(c) {
		return
	}
	v.bootstrapVisitor(c, false)
}

func (v *VisitorSessions) bootstrapVisitor(c *gin.Context, accountsEnabled bool) {
	now := time.Now()
	buyer := v.current(c.Request, now)
	if buyer == 0 {
		var random [8]byte
		if _, err := rand.Read(random[:]); err != nil {
			handleError(c, err)
			return
		}
		buyer = guestNamespace | binary.BigEndian.Uint64(random[:])
		expires := now.Add(visitorLifetime)
		http.SetCookie(c.Writer, &http.Cookie{
			Name: v.cookieName, Value: v.encode(buyer, expires), Path: "/", HttpOnly: true,
			Secure: v.secure, SameSite: http.SameSiteLaxMode, Expires: expires, MaxAge: int(visitorLifetime.Seconds()),
		})
	}
	// Namespaces browser retries and lets a stale tab detect an identity switch; never a credential.
	info := gin.H{"mode": "visitor", "scope": strconv.FormatUint(buyer, 16)}
	if accountsEnabled {
		info["accounts_enabled"] = true
	}
	c.JSON(http.StatusOK, info)
}

func (v *VisitorSessions) require(write bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if v != nil {
			if write && !v.sameOrigin(c) {
				return
			}
			buyer := v.current(c.Request, time.Now())
			if buyer == 0 {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "visitor_session_required"})
				return
			}
			if !matchesStorefrontScope(c, buyer) {
				return
			}
			c.Set(visitorBuyerKey, buyer)
		}
		c.Next()
	}
}
