package donations

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

var eventScopes = []string{
	twitch.ScopeReadFollowers,
	twitch.ScopeReadSubs,
	twitch.ScopeReadBits,
	twitch.ScopeReadRedemptions,
}

func tierLabel(tier string) string {
	switch strings.TrimSpace(tier) {
	case "1000":
		return "Tier 1"
	case "2000":
		return "Tier 2"
	case "3000":
		return "Tier 3"
	default:
		return strings.TrimSpace(tier)
	}
}

func buildTwitchSubscriptions(sess twitch.Session) ([]twitch.SubscriptionSpec, []string, []string, []string) {
	if !sess.Active || sess.UserID == "" {
		return nil, []string{}, []string{}, slices.Clone(eventScopes)
	}
	subs := []twitch.SubscriptionSpec{
		{
			Type:      "stream.online",
			Version:   "1",
			Condition: map[string]string{"broadcaster_user_id": sess.UserID},
		},
		{
			Type:      "stream.offline",
			Version:   "1",
			Condition: map[string]string{"broadcaster_user_id": sess.UserID},
		},
		{
			Type:      "channel.raid",
			Version:   "1",
			Condition: map[string]string{"to_broadcaster_user_id": sess.UserID},
		},
	}
	granted := make([]string, 0, len(eventScopes))
	missing := make([]string, 0, len(eventScopes))

	if sess.HasScope(twitch.ScopeReadFollowers) {
		granted = append(granted, twitch.ScopeReadFollowers)
		subs = append(subs, twitch.SubscriptionSpec{
			Type:    "channel.follow",
			Version: "2",
			Condition: map[string]string{
				"broadcaster_user_id": sess.UserID,
				"moderator_user_id":   sess.UserID,
			},
		})
	} else {
		missing = append(missing, twitch.ScopeReadFollowers)
	}

	if sess.HasScope(twitch.ScopeReadSubs) {
		granted = append(granted, twitch.ScopeReadSubs)
		subs = append(subs,
			twitch.SubscriptionSpec{
				Type:      "channel.subscribe",
				Version:   "1",
				Condition: map[string]string{"broadcaster_user_id": sess.UserID},
			},
			twitch.SubscriptionSpec{
				Type:      "channel.subscription.message",
				Version:   "1",
				Condition: map[string]string{"broadcaster_user_id": sess.UserID},
			},
			twitch.SubscriptionSpec{
				Type:      "channel.subscription.gift",
				Version:   "1",
				Condition: map[string]string{"broadcaster_user_id": sess.UserID},
			},
		)
	} else {
		missing = append(missing, twitch.ScopeReadSubs)
	}

	if sess.HasScope(twitch.ScopeReadBits) {
		granted = append(granted, twitch.ScopeReadBits)
		subs = append(subs, twitch.SubscriptionSpec{
			Type:      "channel.cheer",
			Version:   "1",
			Condition: map[string]string{"broadcaster_user_id": sess.UserID},
		})
	} else {
		missing = append(missing, twitch.ScopeReadBits)
	}

	if sess.HasScope(twitch.ScopeReadRedemptions) || sess.HasScope(twitch.ScopeManageRedemptions) {
		if sess.HasScope(twitch.ScopeReadRedemptions) {
			granted = append(granted, twitch.ScopeReadRedemptions)
		} else {
			granted = append(granted, twitch.ScopeManageRedemptions)
		}
		subs = append(subs, twitch.SubscriptionSpec{
			Type:      "channel.channel_points_custom_reward_redemption.add",
			Version:   "1",
			Condition: map[string]string{"broadcaster_user_id": sess.UserID},
		})
	} else {
		missing = append(missing, twitch.ScopeReadRedemptions)
	}

	topics := make([]string, 0, len(subs))
	for _, spec := range subs {
		topics = append(topics, spec.Type)
	}
	return subs, topics, granted, missing
}

func (s *Service) reconcileTwitchEvents() {
	if s.auth == nil || s.ctx.Err() != nil {
		s.stopTwitchEvents()
		return
	}
	sess := s.auth.Session()
	subs, topics, granted, missing := buildTwitchSubscriptions(sess)
	if !sess.Active || sess.UserID == "" || len(subs) == 0 {
		s.mu.Lock()
		s.twitchStatus = TwitchEventsStatus{
			State:         StateDisconnected,
			ActiveTopics:  []string{},
			GrantedScopes: granted,
			MissingScopes: missing,
		}
		s.mu.Unlock()
		s.stopTwitchEvents()
		s.publishStatus()
		return
	}

	sortedScopes := slices.Clone(granted)
	sort.Strings(sortedScopes)
	key := sess.ClientID + ":" + sess.UserID + ":" + strings.Join(sortedScopes, ",")

	s.mu.Lock()
	if s.twitchKey == key && s.twitchCancel != nil {
		s.twitchStatus.Login = sess.Login
		s.twitchStatus.ActiveTopics = topics
		s.twitchStatus.GrantedScopes = granted
		s.twitchStatus.MissingScopes = missing
		s.mu.Unlock()
		s.publishStatus()
		return
	}
	oldCancel := s.twitchCancel
	oldDone := s.twitchDone
	s.twitchGen++
	gen := s.twitchGen
	s.twitchKey = key
	runCtx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	s.twitchCancel = cancel
	s.twitchDone = done
	s.twitchStatus = TwitchEventsStatus{
		Connected:     false,
		State:         StateConnecting,
		Login:         sess.Login,
		ActiveTopics:  topics,
		GrantedScopes: granted,
		MissingScopes: missing,
	}
	s.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldDone != nil {
		<-oldDone
	}
	s.publishStatus()

	go func() {
		defer close(done)
		twitch.RunEventSub(runCtx, twitch.EventSubConfig{
			WSURL:            s.opts.WSURL,
			SubscriptionsURL: s.opts.SubscriptionsURL,
			ClientID:         sess.ClientID,
			HTTPClient:       s.opts.HTTPClient,
			Subscriptions:    subs,
			Token: func(ctx context.Context, forceRefresh bool) (string, error) {
				if forceRefresh {
					return s.auth.RefreshToken(ctx)
				}
				return s.auth.AccessToken(ctx)
			},
			OnNotification: func(n twitch.Notification) {
				s.handleTwitchNotification(s.ctx, n)
			},
			OnStatus: func(cs twitch.ConnectionStatus) {
				s.mu.Lock()
				if s.twitchGen != gen {
					s.mu.Unlock()
					return
				}
				st := string(cs.State)
				if cs.State == twitch.StateReconnecting {
					st = StateConnecting
				}
				s.twitchStatus.State = st
				s.twitchStatus.Connected = cs.State == twitch.StateConnected
				s.twitchStatus.LastError = SanitizeError(errFromString(cs.LastError))
				s.mu.Unlock()
				s.publishStatus()
			},
		})
	}()
}

func (s *Service) stopTwitchEvents() {
	s.mu.Lock()
	cancel := s.twitchCancel
	done := s.twitchDone
	s.twitchKey = ""
	s.twitchGen++
	s.twitchCancel = nil
	s.twitchDone = nil
	s.twitchStatus.Connected = false
	s.twitchStatus.State = StateDisconnected
	s.twitchStatus.LastError = ""
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) handleTwitchNotification(ctx context.Context, n twitch.Notification) {
	extID := strings.TrimSpace(n.MessageID)
	createdAt := normalizeTimestamp(n.Timestamp)
	if createdAt == "" {
		createdAt = s.opts.Now().UTC().Format(time.RFC3339)
	}
	rec := ChannelEventRecord{
		Provider:    ProviderTwitch,
		ExternalID:  extID,
		PayloadJSON: string(n.Event),
		CreatedAt:   createdAt,
	}
	var redemption *RedemptionEvent

	switch n.SubscriptionType {
	case "stream.online":
		var p struct {
			ID                   string `json:"id"`
			BroadcasterUserLogin string `json:"broadcaster_user_login"`
			BroadcasterUserName  string `json:"broadcaster_user_name"`
			StartedAt            string `json:"started_at"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventStreamOnline
		rec.UserLogin = p.BroadcasterUserLogin
		rec.UserName = p.BroadcasterUserName
		if rec.ExternalID == "" && p.ID != "" {
			rec.ExternalID = "online-" + p.ID
		}
		if ts := normalizeTimestamp(p.StartedAt); ts != "" {
			rec.CreatedAt = ts
		}

	case "stream.offline":
		var p struct {
			BroadcasterUserLogin string `json:"broadcaster_user_login"`
			BroadcasterUserName  string `json:"broadcaster_user_name"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventStreamOffline
		rec.UserLogin = p.BroadcasterUserLogin
		rec.UserName = p.BroadcasterUserName

	case "channel.follow":
		var p struct {
			UserLogin  string `json:"user_login"`
			UserName   string `json:"user_name"`
			FollowedAt string `json:"followed_at"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventFollow
		rec.UserLogin = p.UserLogin
		rec.UserName = p.UserName
		if ts := normalizeTimestamp(p.FollowedAt); ts != "" {
			rec.CreatedAt = ts
		}

	case "channel.subscribe":
		var p struct {
			UserLogin string `json:"user_login"`
			UserName  string `json:"user_name"`
			Tier      string `json:"tier"`
			IsGift    bool   `json:"is_gift"`
		}
		if json.Unmarshal(n.Event, &p) != nil || p.IsGift {
			return
		}
		rec.EventType = EventSub
		rec.UserLogin = p.UserLogin
		rec.UserName = p.UserName
		rec.Months = 1
		rec.Title = tierLabel(p.Tier)

	case "channel.subscription.message":
		var p struct {
			UserLogin        string `json:"user_login"`
			UserName         string `json:"user_name"`
			Tier             string `json:"tier"`
			CumulativeMonths int    `json:"cumulative_months"`
			Message          struct {
				Text string `json:"text"`
			} `json:"message"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventResub
		rec.UserLogin = p.UserLogin
		rec.UserName = p.UserName
		rec.Months = p.CumulativeMonths
		rec.Title = tierLabel(p.Tier)
		rec.Message = p.Message.Text

	case "channel.subscription.gift":
		var p struct {
			UserLogin   string `json:"user_login"`
			UserName    string `json:"user_name"`
			Tier        string `json:"tier"`
			Total       int    `json:"total"`
			IsAnonymous bool   `json:"is_anonymous"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventGiftSub
		if p.IsAnonymous {
			rec.UserName = "Аноним"
		} else {
			rec.UserLogin = p.UserLogin
			rec.UserName = p.UserName
		}
		if p.Total <= 0 {
			p.Total = 1
		}
		rec.Amount = strconv.Itoa(p.Total)
		rec.Title = tierLabel(p.Tier)

	case "channel.raid":
		var p struct {
			FromBroadcasterUserLogin string `json:"from_broadcaster_user_login"`
			FromBroadcasterUserName  string `json:"from_broadcaster_user_name"`
			Viewers                  int    `json:"viewers"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventRaid
		rec.UserLogin = p.FromBroadcasterUserLogin
		rec.UserName = p.FromBroadcasterUserName
		rec.Viewers = p.Viewers

	case "channel.cheer":
		var p struct {
			UserLogin   string `json:"user_login"`
			UserName    string `json:"user_name"`
			Bits        int    `json:"bits"`
			Message     string `json:"message"`
			IsAnonymous bool   `json:"is_anonymous"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventBits
		if p.IsAnonymous {
			rec.UserName = "Аноним"
		} else {
			rec.UserLogin = p.UserLogin
			rec.UserName = p.UserName
		}
		rec.Amount = strconv.Itoa(p.Bits)
		rec.Currency = "BITS"
		rec.Message = p.Message

	case "channel.channel_points_custom_reward_redemption.add":
		var p struct {
			ID        string `json:"id"`
			UserLogin string `json:"user_login"`
			UserName  string `json:"user_name"`
			UserInput string `json:"user_input"`
			Reward    struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"reward"`
		}
		if json.Unmarshal(n.Event, &p) != nil {
			return
		}
		rec.EventType = EventRedemption
		rec.UserLogin = p.UserLogin
		rec.UserName = p.UserName
		rec.Title = p.Reward.Title
		rec.Message = p.UserInput
		if rec.ExternalID == "" && p.ID != "" {
			rec.ExternalID = "redemp-" + p.ID
		}
		redemption = &RedemptionEvent{
			ID:          p.ID,
			RewardID:    p.Reward.ID,
			RewardTitle: p.Reward.Title,
			UserLogin:   p.UserLogin,
			UserName:    p.UserName,
			UserInput:   p.UserInput,
		}

	default:
		return
	}

	if rec.UserName == "" && rec.UserLogin != "" {
		rec.UserName = rec.UserLogin
	}
	saved, inserted, err := s.store.InsertChannelEvent(ctx, rec)
	if err != nil || !inserted {
		return
	}
	s.publishChannelEventRecord(saved, redemption)
	s.publishStatus()
}

func (s *Service) publishChannelEventRecord(rec ChannelEventRecord, redemption *RedemptionEvent) {
	if s.bus == nil {
		return
	}
	user := rec.UserName
	if user == "" {
		user = rec.UserLogin
	}
	ce := ChannelEvent{
		Type:     rec.EventType,
		User:     user,
		Amount:   rec.Amount,
		Currency: rec.Currency,
		Months:   rec.Months,
		Viewers:  rec.Viewers,
		Title:    rec.Title,
		Message:  rec.Message,
	}
	if data, err := json.Marshal(ce); err == nil {
		s.bus.Publish(events.Event{Topic: "channel.event", Data: string(data)})
	}
	if redemption != nil {
		if data, err := json.Marshal(redemption); err == nil {
			s.bus.Publish(events.Event{Topic: "channel.redemption", Data: string(data)})
		}
	}
}

type simpleError string

func (e simpleError) Error() string { return string(e) }

func errFromString(s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return simpleError(s)
}
