package serviceapi

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type AccountObservationComponent uint8

const (
	AccountObservationIdentity AccountObservationComponent = iota + 1
	AccountObservationUsers
	AccountObservationCalls
	AccountObservationAmoMarket
	AccountObservationPipelines
	AccountObservationPipelineCatalog
)

type AccountObservationScope struct {
	PipelinePeriod             PipelinePeriod
	PublicWidgetCodes          []string
	IncludeMarketInstallations bool
	ObservationOnly            bool
	Installation, Integration  uuid.UUID
	Account                    int64
	Generation                 int64
	AuthorizationSequence      int64
}

type ObservedAccountIdentity struct {
	WidgetVersions map[string]string
	CurrentDomain  string
	DisplayName    string
	TimeZone       *string
}

func (ObservedAccountIdentity) isAccountObservation() {}

type ObservedAccountPaymentRequired struct{}

func (ObservedAccountPaymentRequired) isAccountObservation() {}

type ObservedCRMUser struct {
	AdminEmail string `json:"-"`
	AdminPhone string `json:"-"`
	ID         int64
	Name       string
	IsActive   bool
	IsAdmin    bool
}

type ObservedCRMUserRoster []ObservedCRMUser

func (ObservedCRMUserRoster) isAccountObservation() {}

type ObservedAccountCallReport struct {
	TimeZone string
	Months   []ObservedAccountCallMonth
}

type ObservedAccountCallMonth struct {
	From, Until    string
	Count, Seconds int64
}

const MaxCallReportTotal = 1<<53 - 1

func ValidCallReportTotal(count, seconds int64) bool {
	return count >= 0 && count <= MaxCallReportTotal && seconds >= 0 &&
		seconds <= MaxCallReportTotal && (count != 0 || seconds == 0)
}

func CallReportMonths(at time.Time, zone string) ([3]ObservedAccountCallMonth, error) {
	var months [3]ObservedAccountCallMonth
	if zone == "" || zone == "Local" || len(zone) > 128 {
		return months, errors.New("invalid call report time zone")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return months, err
	}
	year, month, _ := at.In(loc).Date()
	for index := range months {
		start := time.Date(year, month-time.Month(len(months)-index), 1, 12, 0, 0, 0, loc)
		months[index] = ObservedAccountCallMonth{
			From: start.Format(time.DateOnly), Until: start.AddDate(0, 1, 0).Format(time.DateOnly),
		}
	}
	return months, nil
}

func (ObservedAccountCallReport) isAccountObservation() {}

type ObservedAmoMarket map[string]bool

func (ObservedAmoMarket) isAccountObservation() {}

type AccountObservationResult interface{ isAccountObservation() }

type AccountObservation struct {
	ObservedAt time.Time
	Result     AccountObservationResult
}

type CoreAccountObservations interface {
	ObserveAccount(context.Context, AccountObservationScope, AccountObservationComponent) (AccountObservation, error)
}

// ObservedMarketInstallations lists public account installations and explicit visibility exclusions.
type ObservedMarketInstallations struct {
	Active   ObservedAmoMarket
	Excluded []string
}

func (ObservedMarketInstallations) isAccountObservation() {}
