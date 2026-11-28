package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAIUsagePriorityExpiryThenMonthlyThenPermanent(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "three-source-usage")
	profile := routingProfile(t, a, "priority-profile", "http://127.0.0.1/v1", "priority-model")
	routingGrant(t, a, 2, profile, "priority-model")
	createGrant := func(uses, days int) aiUsageGrant {
		t.Helper()
		_, code := insertAIUsageCode(t, a, uses, days)
		grant, _, err := a.redeemAIUsageCode(u.ID, code, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	permanent, later, first := createGrant(3, 0), createGrant(2, 30), createGrant(1, 1)
	expired := createGrant(10, 1)
	if _, err := a.db.Exec("UPDATE ai_usage_grants SET expires_at=? WHERE id=?", time.Now().Unix()-1, expired.ID); err != nil {
		t.Fatal(err)
	}
	policy, err := quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || policy.BonusExpiringRemaining != 3 || policy.BonusPermanentRemaining != 3 || policy.view()["remaining"] != 8 {
		t.Fatal("three-source balances are incorrect", policy, err)
	}
	want := []string{first.ID, later.ID, later.ID, "", "", permanent.ID, permanent.ID, permanent.ID}
	for i, source := range want {
		reservation, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
		if err != nil || reservation.BonusGrantID != source {
			t.Fatalf("request %d: got %+v error=%v want grant %q", i, reservation, err, source)
		}
		// A failed request from each source must restore that source and keep
		// the next successful request in the same priority order.
		if i == 0 || i == 3 || i == 5 {
			a.refundAIModel(reservation)
			retry, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
			if err != nil || retry.BonusGrantID != source {
				t.Fatalf("refund for request %d changed source: %+v %v", i, retry, err)
			}
		}
	}
	policy, err = quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || policy.AccountUsed != 8 || policy.MonthlyUsed != 2 || policy.BonusUsed != 6 || policy.BonusRemaining != 0 {
		t.Fatal("priority spending changed monthly/bonus counters", policy, err)
	}
	if _, err = a.reserveAIModel(u, "global", profile, profile.Models[0]); err == nil {
		t.Fatal("exhausted monthly and redeemed balances allowed another request")
	}
	// An expired grant refunded after its expiry stays unavailable.
	fresh := createGrant(1, 1)
	reservation, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
	if err != nil || reservation.BonusGrantID != fresh.ID {
		t.Fatal("new expiring grant was not selected", reservation, err)
	}
	if _, err = a.db.Exec("UPDATE ai_usage_grants SET expires_at=? WHERE id=?", time.Now().Unix()-1, fresh.ID); err != nil {
		t.Fatal(err)
	}
	a.refundAIModel(reservation)
	if _, err = a.reserveAIModel(u, "global", profile, profile.Models[0]); err == nil {
		t.Fatal("refunding an expired grant made it usable")
	}
}

func TestAIUsageUnlimitedMonthlyPreservesPermanentBalance(t *testing.T) {
	a, _ := testApp(t)
	u := routingUser(t, a, "unlimited-priority")
	profile := routingProfile(t, a, "unlimited-priority-api", "http://127.0.0.1/v1", "model")
	routingGrant(t, a, -1, profile, "model")
	for _, days := range []int{0, 1} {
		_, code := insertAIUsageCode(t, a, 1, days)
		if _, _, err := a.redeemAIUsageCode(u.ID, code, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	first, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
	if err != nil || first.BonusGrantID == "" {
		t.Fatal("expiring grant did not precede unlimited monthly allowance", first, err)
	}
	for i := 0; i < 3; i++ {
		reservation, err := a.reserveAIModel(u, "global", profile, profile.Models[0])
		if err != nil || reservation.BonusGrantID != "" {
			t.Fatal("permanent grant consumed with unlimited monthly allowance", reservation, err)
		}
	}
	policy, err := quotaPolicy(a.db, u, profile, profile.Models[0])
	if err != nil || policy.BonusPermanentRemaining != 1 || policy.MonthlyUsed != 3 || policy.BonusUsed != 1 {
		t.Fatal("unlimited usage counters incorrect", policy, err)
	}
}

func TestAIUsageMonthlyAndPermanentConcurrentAcrossWorkers(t *testing.T) {
	a, _ := testApp(t)
	other := secondRedemptionApp(t, a)
	u := routingUser(t, a, "concurrent-priority")
	profile := routingProfile(t, a, "concurrent-priority-api", "http://127.0.0.1/v1", "model")
	routingGrant(t, a, 1, profile, "model")
	_, code := insertAIUsageCode(t, a, 1, 0)
	if _, _, err := a.redeemAIUsageCode(u.ID, code, time.Now()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var monthly, permanent atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(worker *App) {
			defer wg.Done()
			if reservation, err := worker.reserveAIModel(u, "global", profile, profile.Models[0]); err == nil {
				if reservation.BonusGrantID == "" {
					monthly.Add(1)
				} else {
					permanent.Add(1)
				}
			}
		}([]*App{a, other}[i%2])
	}
	wg.Wait()
	if monthly.Load() != 1 || permanent.Load() != 1 {
		t.Fatal("concurrent requests overspent a source", monthly.Load(), permanent.Load())
	}
}
