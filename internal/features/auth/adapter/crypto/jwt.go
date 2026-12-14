package crypto

import (
	"errors"
	"regexp"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/port"
)

const jwtIssuer = "zaywal"

// Ids are UUIDs. Checking the shape here keeps a malformed value out of the ::uuid cast in SQL.
var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// JWT issues and verifies HS256 access tokens (claims: sub, sid, iat, exp, iss).
type JWT struct {
	secret []byte
	ttl    time.Duration
}

func NewJWT(secret string, ttl time.Duration) *JWT { return &JWT{secret: []byte(secret), ttl: ttl} }

type claims struct {
	SID string `json:"sid"`
	jwt.RegisteredClaims
}

func (j *JWT) Issue(userID, sessionID string, now time.Time) (string, time.Duration, error) {
	c := claims{SID: sessionID, RegisteredClaims: jwt.RegisteredClaims{
		Subject: userID, Issuer: jwtIssuer,
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(j.ttl)),
	}}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(j.secret)
	return s, j.ttl, err
}

// Verify checks signature, algorithm, issuer and expiry. A token that is only expired gives
// port.ErrAccessExpired, every other failure gives port.ErrAccessInvalid.
func (j *JWT) Verify(token string, now time.Time) (port.AccessClaims, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return j.secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(jwtIssuer),
		jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithExpirationRequired())
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) && !errors.Is(err, jwt.ErrTokenSignatureInvalid) && !errors.Is(err, jwt.ErrTokenMalformed) {
			return port.AccessClaims{}, port.ErrAccessExpired
		}
		return port.AccessClaims{}, port.ErrAccessInvalid
	}
	if !uuidShape.MatchString(c.Subject) || !uuidShape.MatchString(c.SID) {
		return port.AccessClaims{}, port.ErrAccessInvalid
	}
	return port.AccessClaims{UserID: c.Subject, SessionID: c.SID}, nil
}
