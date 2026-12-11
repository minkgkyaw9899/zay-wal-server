package crypto

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const jwtIssuer = "zaywal"

// JWT issues and verifies HS256 access tokens (claims: sub, sid, iat, exp, iss).
type JWT struct {
	secret []byte
	ttl    time.Duration
}

func NewJWT(secret string, ttl time.Duration) *JWT { return &JWT{secret: []byte(secret), ttl: ttl} }

type Claims struct {
	UserID    string
	SessionID string
}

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

// Verify checks signature, algorithm, issuer and expiry. No route uses it in
// phase 1, the auth middleware of the first protected feature will.
func (j *JWT) Verify(token string, now time.Time) (Claims, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return j.secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(jwtIssuer),
		jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithExpirationRequired())
	if err != nil {
		return Claims{}, errors.New("invalid access token")
	}
	return Claims{UserID: c.Subject, SessionID: c.SID}, nil
}
