package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Claims 与 city_node 共用同一套 HMAC-SHA256 令牌结构，实现单次登录无缝进入城建服与独立战斗服
type Claims struct {
	PlayerID string `json:"pid"`
	Account  string `json:"acc"`
	Nickname string `json:"nick"`
	Platform string `json:"plat"`
	AvatarID string `json:"av"`
	ExpUnix  int64  `json:"exp"`
}

type TokenManager struct {
	secret []byte
	ttl    time.Duration
}

func NewTokenManager(secret string, ttl time.Duration) *TokenManager {
	if secret == "" {
		secret = "yunjian-dev-secret-change-in-prod"
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &TokenManager{secret: []byte(secret), ttl: ttl}
}

func (m *TokenManager) Issue(account, nickname, platform, avatarID string) (string, Claims, error) {
	acc := strings.TrimSpace(account)
	if acc == "" {
		return "", Claims{}, errors.New("account is required")
	}
	nick := strings.TrimSpace(nickname)
	if nick == "" {
		nick = acc
	}
	sum := sha256.Sum256([]byte("yunjian:" + strings.ToLower(acc)))
	pid := fmt.Sprintf("p_%x", sum[:8])
	av := strings.TrimSpace(avatarID)
	if av == "" {
		av = fmt.Sprintf("avatar_%02d", (int(sum[8])%8)+1)
	}
	claims := Claims{
		PlayerID: pid,
		Account:  acc,
		Nickname: nick,
		Platform: platform,
		AvatarID: av,
		ExpUnix:  time.Now().Add(m.ttl).Unix(),
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", Claims{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + m.sign(payload), claims, nil
}

func (m *TokenManager) Verify(token string) (Claims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 {
		return Claims{}, errors.New("malformed token")
	}
	expected := m.sign(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return Claims{}, errors.New("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Claims{}, err
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return Claims{}, err
	}
	if time.Now().Unix() > c.ExpUnix {
		return Claims{}, errors.New("token expired")
	}
	if c.PlayerID == "" {
		return Claims{}, errors.New("missing player id")
	}
	if c.AvatarID == "" {
		c.AvatarID = "avatar_01"
	}
	return c, nil
}

func (m *TokenManager) SignMessage(message string) string {
	return m.sign(message)
}

func (m *TokenManager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
