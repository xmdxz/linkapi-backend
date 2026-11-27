package config

import (
	"errors"
	"regexp"

	"github.com/shopspring/decimal"
)

type SeedanceConfig struct {
	GroupID    int64  `mapstructure:"group_id"`
	AccountID  int64  `mapstructure:"account_id"`
	Price480P  string `mapstructure:"price_480p"`
	Price720P  string `mapstructure:"price_720p"`
	Price1080P string `mapstructure:"price_1080p"`
}

func (c SeedanceConfig) Enabled() bool {
	return c.GroupID > 0 && c.AccountID > 0
}

func (c SeedanceConfig) Prices() map[string]string {
	return map[string]string{"480p": c.Price480P, "720p": c.Price720P, "1080p": c.Price1080P}
}

var seedancePricePattern = regexp.MustCompile(`^(?:[0-9]{1,6})(?:\.[0-9]{1,8})?$`)

func (c SeedanceConfig) validate() error {
	if c.GroupID == 0 && c.AccountID == 0 {
		return nil
	}
	if !c.Enabled() {
		return errors.New("seedance.group_id and seedance.account_id must both be positive")
	}
	for _, price := range c.Prices() {
		value, err := decimal.NewFromString(price)
		if !seedancePricePattern.MatchString(price) || err != nil || !value.IsPositive() {
			return errors.New("seedance requires a positive decimal USD price for every resolution")
		}
	}
	return nil
}
