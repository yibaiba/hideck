package db

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yibaiba/hideck/pkg/simidentity"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CardPolicy 是跟随卡(ICCID)走的可配置策略。SMS 恒开、SMSC 动态取，均不在此。
type CardPolicy struct {
	ICCID                 string `gorm:"column:iccid;primaryKey" json:"iccid"`
	NetworkEnabled        bool   `gorm:"column:network_enabled" json:"network_enabled"`
	VoWiFiEnabled         bool   `gorm:"column:vowifi_enabled" json:"vowifi_enabled"`
	AirplaneEnabled       bool   `gorm:"column:airplane_enabled" json:"airplane_enabled"`
	IPVersion             string `gorm:"column:ip_version" json:"ip_version"`
	APN                   string `gorm:"column:apn" json:"apn"`
	PhoneMode             string `gorm:"column:phone_mode;default:wifi" json:"phone_mode"`            // wifi | cellular | volte
	DataStrategy          string `gorm:"column:data_strategy;default:on_demand" json:"data_strategy"` // always | on_demand
	VowifiUpstreamProxyID string `gorm:"column:vowifi_upstream_proxy_id" json:"vowifi_upstream_proxy_id"`
	LocalPhoneOverride    string `gorm:"column:local_phone_override" json:"local_phone_override"`
	MWIMode               string `gorm:"column:mwi_mode;default:auto" json:"mwi_mode"` // auto | on | off, see hideck#97
	Source                string `gorm:"column:source" json:"source"`                  // auto | user
	// Revision advances with every save of the row, in the same write. A decision
	// made on one revision is stale once the stored revision differs.
	Revision  uint64    `gorm:"column:revision;not null;default:0" json:"-"`
	CreatedAt time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (CardPolicy) TableName() string { return "card_policies" }

// VoWiFiUpstreamProxyDirect 表示这张卡强制直连，不走国家前置代理。
const VoWiFiUpstreamProxyDirect = "direct"

// CanonicalICCID 统一大小写和空白，只去除末尾填充 F，保留中间 A-F。
// 必须用于 card_policies 的所有读写边界——否则 eSIM profile 侧（BCD 解码已剥 F）与
// 运行时身份侧（QMI DMS 原样保留 F）会落成两行不同的策略，UI 读到的对不上。
func CanonicalICCID(iccid string) string {
	return simidentity.CanonicalICCID(iccid)
}

// DefaultCardPolicy 是新卡自动建档用的硬编码安全默认（不落配置文件）。
// 第一次绑定 SIM 时默认飞行，避免新卡一插入就驻网。
func DefaultCardPolicy(iccid string) CardPolicy {
	return CardPolicy{
		ICCID:           CanonicalICCID(iccid),
		NetworkEnabled:  false,
		VoWiFiEnabled:   false,
		AirplaneEnabled: true,
		IPVersion:       "v4",
		APN:             "",
		PhoneMode:       "wifi",
		DataStrategy:    "on_demand",
		MWIMode:         MWIModeAuto,
		Source:          "auto",
	}
}

// NormalizeCardPolicy 仅做字段归一（trim ICCID、空 ip 归一为 v4）。
// 注意：airplane_enabled 表示“用户的纯飞行意图”，独立于 vowifi——不再强制
// vowifi=on ⇒ airplane=on。VoWiFi 接管射频是运行时投影的派生行为（见
// applyPolicyToWorker / resolveAndApplyPolicy 的 VoWiFi 优先分支），不污染存储意图；
// 这样关闭 VoWiFi 后能按存储的飞行意图正确回退（之前是飞行回飞行，之前在线回在线）。
func NormalizeCardPolicy(p *CardPolicy) {
	if p == nil {
		return
	}
	p.ICCID = CanonicalICCID(p.ICCID)
	switch strings.TrimSpace(p.IPVersion) {
	case "v4", "v6", "v4v6":
		p.IPVersion = strings.TrimSpace(p.IPVersion)
	default:
		p.IPVersion = "v4"
	}
	switch strings.TrimSpace(p.PhoneMode) {
	case "wifi", "cellular", "volte", "modem_voice":
		p.PhoneMode = strings.TrimSpace(p.PhoneMode)
	default:
		p.PhoneMode = "wifi"
	}
	switch strings.TrimSpace(p.DataStrategy) {
	case "always", "on_demand":
		p.DataStrategy = strings.TrimSpace(p.DataStrategy)
	default:
		p.DataStrategy = "on_demand"
	}
	p.VowifiUpstreamProxyID = NormalizeVoWiFiUpstreamProxyID(p.VowifiUpstreamProxyID)
	p.MWIMode = NormalizeMWIMode(p.MWIMode)
}

// Voicemail indication (SUBSCRIBE to message-summary): auto follows the carrier
// preset, on always subscribes, off never subscribes.
const (
	MWIModeAuto = "auto"
	MWIModeOn   = "on"
	MWIModeOff  = "off"
)

// NormalizeMWIMode maps unknown values to auto.
func NormalizeMWIMode(mode string) string {
	switch mode = strings.ToLower(strings.TrimSpace(mode)); mode {
	case MWIModeOn, MWIModeOff:
		return mode
	default:
		return MWIModeAuto
	}
}

func NormalizeVoWiFiUpstreamProxyID(id string) string {
	id = strings.TrimSpace(id)
	if strings.EqualFold(id, VoWiFiUpstreamProxyDirect) {
		return VoWiFiUpstreamProxyDirect
	}
	return id
}

// ErrCardPolicyNotFound 表示 DB 中没有该 ICCID 的策略行。
var ErrCardPolicyNotFound = errors.New("card policy not found")

// GetCardPolicy 读一行；缺失返回 ErrCardPolicyNotFound。
func GetCardPolicy(iccid string) (CardPolicy, error) {
	iccid = CanonicalICCID(iccid)
	if iccid == "" || DB == nil {
		return CardPolicy{}, ErrCardPolicyNotFound
	}
	var out CardPolicy
	err := DB.Where("iccid = ?", iccid).First(&out).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return CardPolicy{}, ErrCardPolicyNotFound
	}
	return out, err
}

// UpsertCardPolicy 写入/覆盖一行（归一化不变式后落库）。
func UpsertCardPolicy(p CardPolicy) error {
	_, err := SaveCardPolicy(p)
	return err
}

// SaveCardPolicy writes the row and returns the revision the write produced:
// the previous revision plus one, or for a new row one above every revision
// still in the table. Only the ICCID alias merge deletes rows, at startup and
// at runtime when a live card is first seen under a historical alias; the
// merged row gets a revision above every merged one.
func SaveCardPolicy(p CardPolicy) (uint64, error) {
	if err := prepareCardPolicySave(&p); err != nil {
		return 0, err
	}
	var revision uint64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var err error
		if p.Revision, err = nextCardPolicyRevision(tx); err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "iccid"}},
			DoUpdates: clause.Assignments(cardPolicySaveAssignments(p, gorm.Expr("card_policies.revision + 1"))),
		}).Create(&p).Error; err != nil {
			return err
		}
		return tx.Model(&CardPolicy{}).Where("iccid = ?", p.ICCID).Select("revision").Scan(&revision).Error
	})
	return revision, err
}

// SaveCardPolicyIfRevision writes the row only while its stored revision is
// expected, and returns the stored revision with whether the write happened.
// A newer save is never overwritten; a missing row is not created.
func SaveCardPolicyIfRevision(p CardPolicy, expected uint64) (uint64, bool, error) {
	if err := prepareCardPolicySave(&p); err != nil {
		return 0, false, err
	}
	var revision uint64
	saved := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&CardPolicy{}).Where("iccid = ? AND revision = ?", p.ICCID, expected).
			Updates(cardPolicySaveAssignments(p, gorm.Expr("revision + 1")))
		if res.Error != nil {
			return res.Error
		}
		saved = res.RowsAffected == 1
		return tx.Model(&CardPolicy{}).Where("iccid = ?", p.ICCID).Select("revision").Scan(&revision).Error
	})
	return revision, saved, err
}

func prepareCardPolicySave(p *CardPolicy) error {
	if DB == nil {
		return errors.New("db 未初始化")
	}
	NormalizeCardPolicy(p)
	phone, err := NormalizeManualPhoneNumber(p.LocalPhoneOverride)
	if err != nil {
		return fmt.Errorf("invalid local phone override: %w", err)
	}
	p.LocalPhoneOverride = phone
	if p.ICCID == "" {
		return errors.New("ICCID 为空")
	}
	now := time.Now()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	return nil
}

func cardPolicySaveAssignments(p CardPolicy, revision any) map[string]any {
	return map[string]any{
		"network_enabled":          p.NetworkEnabled,
		"vowifi_enabled":           p.VoWiFiEnabled,
		"airplane_enabled":         p.AirplaneEnabled,
		"ip_version":               p.IPVersion,
		"apn":                      p.APN,
		"phone_mode":               p.PhoneMode,
		"data_strategy":            p.DataStrategy,
		"vowifi_upstream_proxy_id": p.VowifiUpstreamProxyID,
		"local_phone_override":     p.LocalPhoneOverride,
		"mwi_mode":                 p.MWIMode,
		"source":                   p.Source,
		"updated_at":               p.UpdatedAt,
		"revision":                 revision,
	}
}

// ResolveCardPolicy 解析 ICCID→策略；缺失则按默认模板自动建档并返回。
func ResolveCardPolicy(iccid string) (CardPolicy, error) {
	got, err := GetCardPolicy(iccid)
	if err == nil {
		return got, nil
	}
	if !errors.Is(err, ErrCardPolicyNotFound) {
		return CardPolicy{}, err
	}
	if err := createDefaultCardPolicyIfAbsent(iccid); err != nil {
		return CardPolicy{}, err
	}
	return GetCardPolicy(iccid)
}

// createDefaultCardPolicyIfAbsent inserts the default row, leaving a row saved
// meanwhile untouched.
func createDefaultCardPolicyIfAbsent(iccid string) error {
	def := DefaultCardPolicy(iccid)
	if def.ICCID == "" {
		return ErrCardPolicyNotFound
	}
	if err := prepareCardPolicySave(&def); err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var err error
		if def.Revision, err = nextCardPolicyRevision(tx); err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "iccid"}}, DoNothing: true}).Create(&def).Error
	})
}

// nextCardPolicyRevision is one above every revision still in the table; a
// deleted row that held the highest revision can see that revision again.
func nextCardPolicyRevision(tx *gorm.DB) (uint64, error) {
	var newest uint64
	err := tx.Model(&CardPolicy{}).Select("COALESCE(MAX(revision), 0)").Scan(&newest).Error
	return newest + 1, err
}
