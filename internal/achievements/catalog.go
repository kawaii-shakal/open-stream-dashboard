package achievements

// BuiltInCatalog returns 57 built-in Russian viewer achievements spanning bronze, silver, gold, and secret badges.
func BuiltInCatalog() []Achievement {
	mk := func(id, title, desc, icon, cond string, threshold float64, tier string, secret bool, keyword string) Achievement {
		return Achievement{
			ID:            id,
			Title:         title,
			Description:   desc,
			Icon:          icon,
			ConditionType: cond,
			Threshold:     threshold,
			Keyword:       keyword,
			Tier:          tier,
			Secret:        secret,
			Enabled:       true,
			BuiltIn:       true,
		}
	}
	return []Achievement{
		// Chat messages (10)
		mk("chat-1", "Первое слово", "Отправить первое сообщение в чат", "💬", CondChatMessages, 1, TierBronze, false, ""),
		mk("chat-10", "Привет, чат!", "Написать 10 сообщений", "🗨️", CondChatMessages, 10, TierBronze, false, ""),
		mk("chat-50", "Свой человек", "Написать 50 сообщений", "✨", CondChatMessages, 50, TierBronze, false, ""),
		mk("chat-100", "Собеседник", "Написать 100 сообщений", "📢", CondChatMessages, 100, TierBronze, false, ""),
		mk("chat-250", "Душа компании", "Написать 250 сообщений", "🔥", CondChatMessages, 250, TierSilver, false, ""),
		mk("chat-500", "Ветеран чата", "Написать 500 сообщений", "🛡️", CondChatMessages, 500, TierSilver, false, ""),
		mk("chat-1000", "Тысячник", "Написать 1 000 сообщений", "⚡", CondChatMessages, 1000, TierSilver, false, ""),
		mk("chat-2500", "Голос канала", "Написать 2 500 сообщений", "🎙️", CondChatMessages, 2500, TierGold, false, ""),
		mk("chat-5000", "Легенда клавиатуры", "Написать 5 000 сообщений", "⌨️", CondChatMessages, 5000, TierGold, false, ""),
		mk("chat-10000", "Хранитель чата", "Написать 10 000 сообщений", "👑", CondChatMessages, 10000, TierGold, false, ""),

		// Chat active days (5)
		mk("days-2", "Вернулся!", "Писать в чат 2 разных дня", "📅", CondChatDays, 2, TierBronze, false, ""),
		mk("days-7", "Неделя вместе", "Активность в чате 7 дней", "🗓️", CondChatDays, 7, TierBronze, false, ""),
		mk("days-14", "Две недели в строю", "Активность в чате 14 дней", "🌟", CondChatDays, 14, TierSilver, false, ""),
		mk("days-30", "Месяц с каналом", "Активность в чате 30 дней", "🏅", CondChatDays, 30, TierSilver, false, ""),
		mk("days-100", "Сто дней преданности", "Активность в чате 100 дней", "💎", CondChatDays, 100, TierGold, false, ""),

		// First chatter (3)
		mk("first-1", "Ранняя пташка", "Написать первым за день", "🐦", CondChatFirst, 1, TierBronze, false, ""),
		mk("first-5", "Жаворонок", "Быть первым в чате 5 дней", "🌅", CondChatFirst, 5, TierSilver, false, ""),
		mk("first-15", "Хранитель рассвета", "Быть первым в чате 15 дней", "☀️", CondChatFirst, 15, TierGold, true, ""),

		// Long messages (3)
		mk("len-100", "Развёрнутый ответ", "Сообщение длиннее 100 символов", "📝", CondChatLength, 100, TierBronze, false, ""),
		mk("len-200", "Оратор", "Сообщение длиннее 200 символов", "📜", CondChatLength, 200, TierSilver, false, ""),
		mk("len-350", "Романист", "Сообщение длиннее 350 символов", "📚", CondChatLength, 350, TierGold, true, ""),

		// Emotes (3)
		mk("emote-1", "Смайлик", "Отправить сообщение с эмоутом", "😄", CondChatEmotes, 1, TierBronze, false, ""),
		mk("emote-10", "Мастер эмоций", "Использовать 10 эмоутов", "🎭", CondChatEmotes, 10, TierSilver, false, ""),
		mk("emote-50", "Эмоут-машина", "Использовать 50 эмоутов", "🤪", CondChatEmotes, 50, TierGold, false, ""),

		// Keywords (4)
		mk("kw-gg", "Честная игра", "Написать «gg» в чате", "🤝", CondChatKeyword, 1, TierBronze, false, "gg"),
		mk("kw-privet", "Вежливость", "Поздороваться словом «привет»", "👋", CondChatKeyword, 1, TierBronze, false, "привет"),
		mk("kw-spasibo", "Благодарность", "Написать «спасибо»", "🙏", CondChatKeyword, 1, TierBronze, false, "спасибо"),
		mk("kw-f", "Секретный салют", "Почтить память кнопкой F", "🫡", CondChatKeyword, 1, TierSilver, true, "f"),

		// Donations count (4)
		mk("don-cnt-1", "Первый вклад", "Поддержать стрим донатом", "🪙", CondDonationsCount, 1, TierBronze, false, ""),
		mk("don-cnt-5", "Постоянный спонсор", "Сделать 5 донатов", "💰", CondDonationsCount, 5, TierSilver, false, ""),
		mk("don-cnt-10", "Меценат", "Сделать 10 донатов", "💎", CondDonationsCount, 10, TierSilver, false, ""),
		mk("don-cnt-25", "Золотой патрон", "Сделать 25 донатов", "🏛️", CondDonationsCount, 25, TierGold, false, ""),

		// Donations total (5)
		mk("don-tot-100", "На чай", "Донатов на сумму от 100", "☕", CondDonationsTotal, 100, TierBronze, false, ""),
		mk("don-tot-500", "На кофе и печеньки", "Донатов на сумму от 500", "🍩", CondDonationsTotal, 500, TierBronze, false, ""),
		mk("don-tot-1000", "Серьёзная поддержка", "Донатов на сумму от 1 000", "💸", CondDonationsTotal, 1000, TierSilver, false, ""),
		mk("don-tot-5000", "Герой стрима", "Донатов на сумму от 5 000", "🚀", CondDonationsTotal, 5000, TierGold, false, ""),
		mk("don-tot-10000", "Легенда донатов", "Донатов на сумму от 10 000", "🌠", CondDonationsTotal, 10000, TierGold, true, ""),

		// Single biggest donation (3)
		mk("don-big-500", "Заметный жест", "Разовый донат от 500", "🎁", CondDonationSingle, 500, TierBronze, false, ""),
		mk("don-big-2000", "Крупный калибр", "Разовый донат от 2 000", "🏆", CondDonationSingle, 2000, TierSilver, false, ""),
		mk("don-big-5000", "Королевский донат", "Разовый донат от 5 000", "👑", CondDonationSingle, 5000, TierGold, true, ""),

		// Subs & gifts (6)
		mk("sub-1", "Подписчик", "Оформить подписку на канал", "⭐", CondSubsCount, 1, TierBronze, false, ""),
		mk("sub-3", "На волне", "3 подписки или продления", "🌟", CondSubsCount, 3, TierSilver, false, ""),
		mk("sub-12", "Год на канале", "12 подписок или продлений", "🎖️", CondSubsCount, 12, TierGold, false, ""),
		mk("gift-1", "Добрый даритель", "Подарить первую подписку", "🎀", CondGiftsGiven, 1, TierBronze, false, ""),
		mk("gift-5", "Щедрая душа", "Подарить 5 подписок", "🎉", CondGiftsGiven, 5, TierSilver, false, ""),
		mk("gift-20", "Санта канала", "Подарить 20 подписок", "🎅", CondGiftsGiven, 20, TierGold, false, ""),

		// Bits (3)
		mk("bits-100", "Искра битсов", "Отправить 100 Bits", "💠", CondBitsTotal, 100, TierBronze, false, ""),
		mk("bits-1000", "Битс-шторм", "Отправить 1 000 Bits", "🔷", CondBitsTotal, 1000, TierSilver, false, ""),
		mk("bits-5000", "Кристальный магнат", "Отправить 5 000 Bits", "💎", CondBitsTotal, 5000, TierGold, false, ""),

		// Raids (4)
		mk("raid-1", "Командир рейда", "Привести рейд на канал", "🚢", CondRaidsCount, 1, TierBronze, false, ""),
		mk("raid-5", "Адмирал", "Привести 5 рейдов", "⚓", CondRaidsCount, 5, TierGold, false, ""),
		mk("raid-v-10", "Отряд друзей", "Рейд от 10 зрителей", "🛡️", CondRaidViewers, 10, TierSilver, false, ""),
		mk("raid-v-50", "Армия рейда", "Рейд от 50 зрителей", "⚔️", CondRaidViewers, 50, TierGold, true, ""),

		// Follows (1)
		mk("follow-1", "Новый друг", "Отследить канал", "💚", CondFollows, 1, TierBronze, false, ""),

		// Channel point redemptions (1)
		mk("redeem-5", "Коллекционер баллов", "Использовать 5 наград за баллы", "🎯", CondRedemptionsCount, 5, TierBronze, false, ""),

		// Gacha hooks (2, fed in Phase 4.3)
		mk("gacha-1", "Первая карта", "Открыть первую карточку гачи", "🃏", CondGachaPulls, 1, TierBronze, false, ""),
		mk("gacha-10", "Искатель редкостей", "Открыть 10 карточек гачи", "✨", CondGachaPulls, 10, TierSilver, false, ""),
	}
}
