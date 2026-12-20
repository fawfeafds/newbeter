package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	tb "gopkg.in/telebot.v3"
)

// Config — зовнішня конфігурація бота (читається з файлу config.json)
type Config struct {
	BotToken string `json:"bot_token"` // токен бота від @BotFather
	AdminID  int64  `json:"admin_id"`  // Telegram ID адміна
}

// orderStep — поточний крок оформлення заявки користувачем
type orderStep int

const (
	stepNone        orderStep = iota // заявки немає, опитування не активне
	stepProject                      // чекаємо вибір типу проєкту (inline-кнопка)
	stepDescription                  // чекаємо текстовий опис задачі
	stepBudget                       // чекаємо відповідь про бюджет
)

// order — дані заявки, що формується під час опитування
type order struct {
	Step        orderStep
	ProjectType string
	Description string
	Budget      string // бюджет, підставлений калькулятором (якщо обраний там)
}

// calcStep — поточний крок калькулятора вартості
type calcStep int

const (
	calcNone   calcStep = iota // калькулятор не активний
	calcType                   // чекаємо тип проєкту
	calcExtras                 // чекаємо додаткові функції
	calcUrgency                // чекаємо терміновість
)

// calcState — стан калькулятора вартості одного користувача
type calcState struct {
	Step        calcStep
	ProjectType string
	BasePrice   int
	ExtrasName  string
	ExtrasPrice int
	UrgentName  string
	UrgentPrice int
}

// стани опитування та калькулятора для кожного користувача (ключ — Telegram UserID)
var (
	states     = make(map[int64]*order)
	calcStates = make(map[int64]*calcState)
	statesMu   sync.Mutex // захищає обидві map від одночасного доступу горутин

	bot     *tb.Bot         // глобальний екземпляр бота
	adminID int64           // ID адміна з config.json
	mainMenu   *tb.ReplyMarkup // головне меню з reply-кнопками
	orderMenu  *tb.ReplyMarkup // inline-меню кроку 1 (тип проєкту + скасування)
	cancelMenu *tb.ReplyMarkup // inline-меню лише з кнопкою скасування

	// inline-кнопки опитування
	btnTypeBot  tb.Btn
	btnTypeSite tb.Btn
	btnTypeExe  tb.Btn
	btnCancel   tb.Btn

	// адмін-кнопки керування заявкою (у data при надсиланні підставляється ID клієнта)
	btnAccept tb.Btn
	btnReject tb.Btn

	// кнопки калькулятора вартості
	btnCalcBot    tb.Btn
	btnCalcSite   tb.Btn
	btnCalcExe    tb.Btn
	btnCalcDb     tb.Btn
	btnCalcAdmin  tb.Btn
	btnCalcNone   tb.Btn
	btnCalcUrgent tb.Btn
	btnCalcNormal tb.Btn
	btnCalcOrder  tb.Btn
)

// getOrder повертає копію стану опитування користувача
func getOrder(userID int64) order {
	statesMu.Lock()
	defer statesMu.Unlock()
	if o, ok := states[userID]; ok {
		return *o
	}
	return order{}
}

// updateOrder безпечно змінює стан опитування користувача під мьютексом
func updateOrder(userID int64, fn func(*order)) {
	statesMu.Lock()
	defer statesMu.Unlock()
	o, ok := states[userID]
	if !ok {
		o = &order{}
		states[userID] = o
	}
	fn(o)
}

// getCalc повертає копію стану калькулятора користувача
func getCalc(userID int64) calcState {
	statesMu.Lock()
	defer statesMu.Unlock()
	if st, ok := calcStates[userID]; ok {
		return *st
	}
	return calcState{}
}

// updateCalc безпечно змінює стан калькулятора користувача під мьютексом
func updateCalc(userID int64, fn func(*calcState)) {
	statesMu.Lock()
	defer statesMu.Unlock()
	st, ok := calcStates[userID]
	if !ok {
		st = &calcState{}
		calcStates[userID] = st
	}
	fn(st)
}

// loadConfig читає config.json; якщо файлу немає — створює шаблон,
// виводить підказку у консоль і повертає помилку (програма завершить роботу)
func loadConfig() (*Config, error) {
	data, err := os.ReadFile("config.json")
	if err != nil {
		if os.IsNotExist(err) {
			// створюємо шаблон конфігурації
			template := []byte("{\n  \"bot_token\": \"ВСТАВ_TУТ_ТОКЕН_ВІД_BOTFATHER\",\n  \"admin_id\": 0\n}\n")
			if werr := os.WriteFile("config.json", template, 0644); werr != nil {
				log.Println("Не вдалося створити config.json:", werr)
			}
			// виводимо підказку, що саме треба заповнити
			fmt.Println("Файл config.json не знайдено — створено шаблон.")
			fmt.Println("Заповни config.json: \"bot_token\" (токен від @BotFather) та \"admin_id\" (твій Telegram ID).")
			return nil, err
		}
		return nil, err
	}

	// розбираємо JSON-конфігурацію
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		fmt.Println("Помилка читання config.json:", err)
		return nil, err
	}

	// перевіряємо, що обов'язкові поля заповнені
	if cfg.BotToken == "" || cfg.AdminID == 0 {
		fmt.Println("У config.json не заповнені \"bot_token\" або \"admin_id\".")
		return nil, fmt.Errorf("config.json заповнений не повністю")
	}
	return &cfg, nil
}

// main — точка входу програми
func main() {
	// читаємо конфігурацію; у разі помилки (немає файлу) просто завершуємо роботу
	cfg, err := loadConfig()
	if err != nil {
		return
	}
	adminID = cfg.AdminID

	// створюємо бота з довгоопитуванням (long polling, без відкритих портів)
	bot, err = tb.NewBot(tb.Settings{
		Token:  cfg.BotToken,
		Poller: &tb.LongPoller{Timeout: 10 * time.Second},
	})
	if err != nil {
		log.Fatal("Не вдалося створити бота: ", err)
	}

	// головне меню з reply-кнопками (залишається під повідомленнями)
	mainMenu = &tb.ReplyMarkup{ResizeKeyboard: true}
	mainMenu.Reply(
		mainMenu.Row(mainMenu.Text("Замовити розробку")),
		mainMenu.Row(mainMenu.Text("Прайс"), mainMenu.Text("Що я вмію")),
		mainMenu.Row(mainMenu.Text("Про мене"), mainMenu.Text("Підтримка")),
		mainMenu.Row(mainMenu.Text("Розрахувати вартість"), mainMenu.Text("Приклади робіт")),
	)

	// inline-кнопки для покрокового опитування
	tmp := &tb.ReplyMarkup{}
	// УВАГА: unique-ключі кнопок не можуть містити двокрапку —
	// regex бібліотеки для callback'ів приймає лише літери, цифри, _ і -
	btnTypeBot = tmp.Data("Telegram-бот", "type_bot")
	btnTypeSite = tmp.Data("Веб-сайт", "type_site")
	btnTypeExe = tmp.Data("Утиліта .exe", "type_exe")
	btnCancel = tmp.Data("❌ Скасувати", "cancel")

	// меню кроку 1: типи проєкту + скасування
	orderMenu = &tb.ReplyMarkup{}
	orderMenu.Inline(
		orderMenu.Row(btnTypeBot),
		orderMenu.Row(btnTypeSite),
		orderMenu.Row(btnTypeExe),
		orderMenu.Row(btnCancel),
	)

	// меню для кроків 2 та 3: лише скасування
	cancelMenu = &tb.ReplyMarkup{}
	cancelMenu.Inline(cancelMenu.Row(btnCancel))

	// адмін-кнопки керування заявкою
	btnAccept = tmp.Data("✅ Взяти в роботу", "order_accept")
	btnReject = tmp.Data("❌ Відхилити", "order_reject")

	// кнопки калькулятора вартості
	btnCalcBot = tmp.Data("Telegram-бот (400 ₴)", "calc_type_bot")
	btnCalcSite = tmp.Data("Веб-сайт (600 ₴)", "calc_type_site")
	btnCalcExe = tmp.Data("Утиліта .exe (600 ₴)", "calc_type_exe")
	btnCalcDb = tmp.Data("База даних (+200 ₴)", "calc_extra_db")
	btnCalcAdmin = tmp.Data("Адмін-панель (+250 ₴)", "calc_extra_admin")
	btnCalcNone = tmp.Data("Без додаткових функцій (+0 ₴)", "calc_extra_none")
	btnCalcUrgent = tmp.Data("Терміново (+200 ₴)", "calc_urgent_yes")
	btnCalcNormal = tmp.Data("Звичайно (+0 ₴)", "calc_urgent_no")
	btnCalcOrder = tmp.Data("Оформити це замовлення", "calc_order")

	// обробники команд
	bot.Handle("/start", startHandler)
	bot.Handle("/reply", replyHandler)
	bot.Handle("/about", aboutHandler)
	bot.Handle("/support", supportHandler)
	bot.Handle("/help", helpHandler)
	// жарти доступні кількома назвами команди
	bot.Handle("/lol", likeHandler)
	bot.Handle("/like67ok", likeHandler)
	bot.Handle("/смішнявка", likeHandler)

	// обробники reply-кнопок головного меню
	bot.Handle("Прайс", priceHandler)
	bot.Handle("Що я вмію", skillsHandler)
	bot.Handle("Замовити розробку", orderHandler)
	bot.Handle("Про мене", aboutHandler)
	bot.Handle("Підтримка", supportHandler)
	bot.Handle("Розрахувати вартість", calcStartHandler)
	bot.Handle("Приклади робіт", portfolioHandler)

	// обробники inline-кнопок опитування (endpoint — унікальний рядковий ключ кнопки)
	bot.Handle(btnTypeBot.CallbackUnique(), func(c tb.Context) error {
		return projectTypeHandler(c, "Telegram-бот")
	})
	bot.Handle(btnTypeSite.CallbackUnique(), func(c tb.Context) error {
		return projectTypeHandler(c, "Веб-сайт")
	})
	bot.Handle(btnTypeExe.CallbackUnique(), func(c tb.Context) error {
		return projectTypeHandler(c, "Утиліта .exe")
	})
	bot.Handle(btnCancel.CallbackUnique(), cancelHandler)

	// адмін-кнопки керування заявкою
	bot.Handle(btnAccept.CallbackUnique(), func(c tb.Context) error {
		return adminOrderHandler(c, true)
	})
	bot.Handle(btnReject.CallbackUnique(), func(c tb.Context) error {
		return adminOrderHandler(c, false)
	})

	// калькулятор вартості: крок 1 — тип проєкту
	bot.Handle(btnCalcBot.CallbackUnique(), func(c tb.Context) error {
		return calcTypeHandler(c, "Telegram-бот", 400)
	})
	bot.Handle(btnCalcSite.CallbackUnique(), func(c tb.Context) error {
		return calcTypeHandler(c, "Веб-сайт", 600)
	})
	bot.Handle(btnCalcExe.CallbackUnique(), func(c tb.Context) error {
		return calcTypeHandler(c, "Утиліта .exe", 600)
	})
	// калькулятор: крок 2 — додаткові функції
	bot.Handle(btnCalcDb.CallbackUnique(), func(c tb.Context) error {
		return calcExtrasHandler(c, "База даних", 200)
	})
	bot.Handle(btnCalcAdmin.CallbackUnique(), func(c tb.Context) error {
		return calcExtrasHandler(c, "Адмін-панель", 250)
	})
	bot.Handle(btnCalcNone.CallbackUnique(), func(c tb.Context) error {
		return calcExtrasHandler(c, "Без додаткових функцій", 0)
	})
	// калькулятор: крок 3 — терміновість
	bot.Handle(btnCalcUrgent.CallbackUnique(), func(c tb.Context) error {
		return calcUrgencyHandler(c, "Терміново", 200)
	})
	bot.Handle(btnCalcNormal.CallbackUnique(), func(c tb.Context) error {
		return calcUrgencyHandler(c, "Звичайно", 0)
	})
	// калькулятор: фінальна кнопка оформлення замовлення
	bot.Handle(btnCalcOrder.CallbackUnique(), calcOrderHandler)

	// обробник усіх інших текстових повідомлень
	bot.Handle(tb.OnText, textHandler)

	// запасний обробник невідомих callback'ів: логує їх у консоль і
	// попереджає користувача, якщо натиснута стара кнопка зі старого повідомлення
	bot.Handle(tb.OnCallback, func(c tb.Context) error {
		log.Printf("Невідомий callback (старе повідомлення?): %q", c.Callback().Data)
		return c.Respond(&tb.CallbackResponse{
			Text:      "Кнопка застаріла. Натисни /start і оформи замовлення заново.",
			ShowAlert: true,
		})
	})

	// запускаємо бота (блокувальний виклик)
	log.Println("Бот запущено")
	bot.Start()
}

// startHandler вітає користувача та показує головне меню
func startHandler(c tb.Context) error {
	return c.Send("Привіт! 👋 Я бот для прийому замовлень на розробку.\nОберіть дію через меню нижче:", mainMenu)
}

// priceHandler відповідає на кнопку "Прайс"
func priceHandler(c tb.Context) error {
	return c.Send(`💼 Прайс на розробку:

🤖 Telegram-боти — від 300 до 800 ₴
🌐 Веб-сайти та лендінги — від 500 до 900 ₴
⚙️ Утиліти та .exe-інструменти — від 600 до 1000 ₴

Точна вартість залежить від складності.
Оберіть «Замовити розробку» — і обговоримо деталі!`)
}

// skillsHandler відповідає на кнопку "Що я вмію"
func skillsHandler(c tb.Context) error {
	return c.Send(`🛠 Що я вмію:

🤖 Telegram-ботів — прийом замовлень, сповіщення, інтеграції з API
🌐 Веб-сайтів та вебзастосунків — лендінги, кабінети, панелі керування
⚙️ Утиліт та .exe-інструментів — автоматизація, моніторинг, обробка даних

Усе це пишу мовою Go: швидко, стабільно й без зайвих залежностей.`)
}

// portfolioHandler показує приклади робіт (кнопка "Приклади робіт")
func portfolioHandler(c tb.Context) error {
	return c.Send(`💼 Приклади робіт

1) Real-Time PC Monitor
Веб-панель моніторингу процесора, RAM, мережі та керування процесами на Go + WebSockets.

2) Ultra Password Generator
Консольна .exe утиліта для криптостійких паролів з автокопіюванням у буфер обміну.

Хочеш щось подібне? Обери «Замовити розробку»!`)
}

// orderHandler запускає покрокове опитування (крок 1 — тип проєкту)
func orderHandler(c tb.Context) error {
	// скидаємо попередні відповіді та переходимо в стан очікування типу проєкту
	updateOrder(c.Sender().ID, func(o *order) {
		o.Step = stepProject
		o.ProjectType = ""
		o.Description = ""
		o.Budget = ""
	})

	return c.Send("Крок 1/3: Який тип проєкту вас цікавить?", orderMenu)
}

// projectTypeHandler обробляє вибір типу проєкту (крок 1 → крок 2)
func projectTypeHandler(c tb.Context, projectType string) error {
	userID := c.Sender().ID

	// приймаємо відповідь лише якщо зараз активний крок 1
	if getOrder(userID).Step != stepProject {
		return c.Send("Опитування не активне. Натисніть «Замовити розробку», щоб почати.")
	}

	// зберігаємо тип проєкту та переходимо до опису задачі
	updateOrder(userID, func(o *order) {
		o.ProjectType = projectType
		o.Step = stepDescription
	})

	// відповідаємо на callback, щоб прибрати індикатор завантаження біля кнопки
	c.Respond(&tb.CallbackResponse{})
	return c.Send("Крок 2/3: Опишіть задачу — що має робити проєкт?", cancelMenu)
}

// calcStartHandler запускає калькулятор вартості (крок 1 — тип проєкту)
func calcStartHandler(c tb.Context) error {
	userID := c.Sender().ID
	// скидаємо попередній розрахунок
	updateCalc(userID, func(st *calcState) { *st = calcState{Step: calcType} })

	// inline-кнопки типів проєкту + скасування
	markup := &tb.ReplyMarkup{}
	markup.Inline(
		markup.Row(btnCalcBot),
		markup.Row(btnCalcSite),
		markup.Row(btnCalcExe),
		markup.Row(btnCancel),
	)
	return c.Send("Крок 1/3 калькулятора: Обери тип проєкту:", markup)
}

// calcTypeHandler зберігає тип проєкту (крок 1 → крок 2)
func calcTypeHandler(c tb.Context, projectType string, basePrice int) error {
	userID := c.Sender().ID
	if getCalc(userID).Step != calcType {
		return c.Send("Калькулятор не активний. Натисни «Розрахувати вартість» заново.")
	}

	updateCalc(userID, func(st *calcState) {
		st.ProjectType = projectType
		st.BasePrice = basePrice
		st.Step = calcExtras
	})
	c.Respond(&tb.CallbackResponse{})

	// inline-кнопки додаткових функцій + скасування
	markup := &tb.ReplyMarkup{}
	markup.Inline(
		markup.Row(btnCalcDb),
		markup.Row(btnCalcAdmin),
		markup.Row(btnCalcNone),
		markup.Row(btnCancel),
	)
	return c.Send("Крок 2/3: Додаткові функції?", markup)
}

// calcExtrasHandler зберігає додаткові функції (крок 2 → крок 3)
func calcExtrasHandler(c tb.Context, extrasName string, extrasPrice int) error {
	userID := c.Sender().ID
	if getCalc(userID).Step != calcExtras {
		return c.Send("Калькулятор не активний. Натисни «Розрахувати вартість» заново.")
	}

	updateCalc(userID, func(st *calcState) {
		st.ExtrasName = extrasName
		st.ExtrasPrice = extrasPrice
		st.Step = calcUrgency
	})
	c.Respond(&tb.CallbackResponse{})

	// inline-кнопки терміновості + скасування
	markup := &tb.ReplyMarkup{}
	markup.Inline(
		markup.Row(btnCalcUrgent),
		markup.Row(btnCalcNormal),
		markup.Row(btnCancel),
	)
	return c.Send("Крок 3/3: Терміновість?", markup)
}

// calcUrgencyHandler зберігає терміновість і показує підсумкову вартість
func calcUrgencyHandler(c tb.Context, urgentName string, urgentPrice int) error {
	userID := c.Sender().ID
	st := getCalc(userID)
	if st.Step != calcUrgency {
		return c.Send("Калькулятор не активний. Натисни «Розрахувати вартість» заново.")
	}

	// зберігаємо терміновість та завершуємо розрахунок
	st.UrgentName = urgentName
	st.UrgentPrice = urgentPrice
	st.Step = calcNone
	updateCalc(userID, func(state *calcState) { *state = st })
	c.Respond(&tb.CallbackResponse{})

	total := st.BasePrice + st.ExtrasPrice + st.UrgentPrice

	// фінальна кнопка: у data передаємо тип проєкту та підсумковий бюджет
	orderBtn := btnCalcOrder
	orderBtn.Data = fmt.Sprintf("%s|%d", st.ProjectType, total)
	markup := &tb.ReplyMarkup{}
	markup.Inline(markup.Row(orderBtn))

	return c.Send(fmt.Sprintf(
		"💵 Орієнтовна вартість: %d ₴\nТип: %s\nДодаткові функції: %s\nТерміновість: %s",
		total, st.ProjectType, st.ExtrasName, st.UrgentName,
	), markup)
}

// calcOrderHandler переводить клієнта в оформлення заявки
// з уже підставленими типом проєкту та бюджетом
func calcOrderHandler(c tb.Context) error {
	userID := c.Sender().ID
	// у data кнопки: "Тип проєкту|бюджет"
	parts := strings.SplitN(c.Callback().Data, "|", 2)
	if len(parts) != 2 {
		return c.Send("Не вдалося прочитати розрахунок. Натисни «Розрахувати вартість» заново.")
	}
	if _, err := strconv.Atoi(parts[1]); err != nil {
		return c.Send("Некоректний бюджет. Натисни «Розрахувати вартість» заново.")
	}

	// підставляємо тип і бюджет у заявку та переходимо одразу до опису задачі
	updateOrder(userID, func(o *order) {
		o.Step = stepDescription
		o.ProjectType = parts[0]
		o.Budget = parts[1]
		o.Description = ""
	})

	c.Respond(&tb.CallbackResponse{})
	return c.Send("Тип і бюджет уже обрані. Залишилось описати задачу — що має робити проєкт?", cancelMenu)
}

// adminOrderHandler обробляє адмін-кнопки заявки: взяти в роботу або відхилити
func adminOrderHandler(c tb.Context, accept bool) error {
	// кнопки доступні лише адміну
	if c.Sender().ID != adminID {
		return c.Respond(&tb.CallbackResponse{Text: "У вас немає прав.", ShowAlert: true})
	}

	// ID клієнта передається в data кнопки
	clientID, err := strconv.ParseInt(c.Callback().Data, 10, 64)
	if err != nil {
		return c.Respond(&tb.CallbackResponse{Text: "Некоректний ID клієнта.", ShowAlert: true})
	}

	// текст для клієнта та статус для адміна
	clientText := "На жаль, зараз розробник не може взяти це замовлення."
	adminStatus := "Статус: Відхилено"
	if accept {
		clientText = "Ваше замовлення прийнято в роботу! Розробник скоро зв'яжеться з вами."
		adminStatus = "Статус: Прийнято"
	}

	// надсилаємо повідомлення клієнту
	if _, err := bot.Send(tb.ChatID(clientID), clientText); err != nil {
		log.Println("Не вдалося надіслати клієнту:", err)
	}

	// оновлюємо текст заявки в адміна, додаючи статус (кнопки при цьому зникають)
	cb := c.Callback()
	if cb.Message != nil {
		c.Edit(cb.Message.Text + "\n\n" + adminStatus)
	}

	return c.Respond(&tb.CallbackResponse{})
}

// textHandler обробляє текстові відповіді на кроках опитування,
// а також є запасним обробником для текстів кнопок головного меню
func textHandler(c tb.Context) error {
	userID := c.Sender().ID
	o := getOrder(userID)

	// поза опитуванням: якщо точний збіг з кнопкою не спрацював
	// (наприклад, через пробіли в тексті), розпізнаємо кнопку спрощено
	if o.Step == stepNone {
		switch strings.TrimSpace(c.Text()) {
		case "Прайс":
			return priceHandler(c)
		case "Що я вмію":
			return skillsHandler(c)
		case "Замовити розробку":
			return orderHandler(c)
		case "Про мене":
			return aboutHandler(c)
		case "Підтримка":
			return supportHandler(c)
		case "Розрахувати вартість":
			return calcStartHandler(c)
		case "Приклади робіт":
			return portfolioHandler(c)
		default:
			// для діагностики логуємо, який саме текст прийшов у консоль
			log.Printf("Текст без обробника: %q", c.Text())
			return nil
		}
	}

	switch o.Step {
	case stepDescription:
		// якщо бюджет уже обраний у калькуляторі — одразу завершуємо заявку
		if o.Budget != "" {
			return finishOrder(c, c.Text(), o.Budget)
		}
		// крок 2: зберігаємо опис задачі та переходимо до бюджету
		updateOrder(userID, func(st *order) {
			st.Description = c.Text()
			st.Step = stepBudget
		})
		return c.Send("Крок 3/3: Який орієнтовний бюджет проєкту?", cancelMenu)

	case stepBudget:
		// крок 3: формуємо повну заявку з усіх відповідей
		return finishOrder(c, o.Description, c.Text())

	default:
		return nil
	}
}

// finishOrder завершує заявку: зберігає її у файл, надсилає адміну й дякує клієнту
func finishOrder(c tb.Context, description, budget string) error {
	userID := c.Sender().ID

	// формуємо повну заявку з усіх відповідей
	final := getOrder(userID)
	final.Description = description
	final.Budget = budget
	final.Step = stepNone

	// скидаємо стан опитування користувача
	updateOrder(userID, func(st *order) { *st = order{} })

	// зберігаємо заявку у файл та надсилаємо адміну
	saveOrder(c, final, budget)

	// дякуємо клієнту та повертаємо головне меню
	return c.Send("Дякую! ✅ Заявку надіслано. Я зв'яжусь з вами найближчим часом.", mainMenu)
}

// cancelHandler скасовує оформлення заявки або калькулятор на будь-якому кроці
func cancelHandler(c tb.Context) error {
	userID := c.Sender().ID
	// скидаємо стани опитування та калькулятора
	updateOrder(userID, func(o *order) { *o = order{} })
	updateCalc(userID, func(st *calcState) { *st = calcState{} })

	// відповідаємо на callback, щоб прибрати індикатор завантаження
	c.Respond(&tb.CallbackResponse{})
	// редагуємо повідомлення з кнопками (або надсилаємо нове, якщо редагування неможливе)
	return c.EditOrSend("❌ Оформлення скасовано.")
}

// saveOrder зберігає заявку у orders.txt та надсилає її адміну з кнопками керування
func saveOrder(c tb.Context, o order, budget string) {
	sender := c.Sender()

	// повне ім'я клієнта
	name := strings.TrimSpace(sender.FirstName + " " + sender.LastName)

	// контакти клієнта: @username та пряме посилання, якщо username є
	contact := name
	if sender.Username != "" {
		contact += fmt.Sprintf(" (@%s, t.me/%s)", sender.Username, sender.Username)
	} else {
		contact += " (без username)"
	}

	// текст заявки — однаковий для файлу та повідомлення адміну;
	// внизу підказка, як адміну відповісти клієнту
	text := fmt.Sprintf(
		"📋 Нова заявка\nДата: %s\nКлієнт: %s (ID: %d)\nТип проєкту: %s\nОпис задачі: %s\nБюджет: %s\n\n✅ Щоб відповісти клієнту, напиши йому особисто або використай команду:\n/reply %d <твій текст>",
		time.Now().Format("02.01.2006 15:04"),
		contact,
		sender.ID,
		o.ProjectType,
		o.Description,
		budget,
		sender.ID,
	)

	// дописуємо заявку у файл orders.txt (створюємо файл, якщо його немає)
	if f, err := os.OpenFile("orders.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644); err == nil {
		fmt.Fprintln(f, text)
		fmt.Fprintln(f) // порожній рядок між заявками
		f.Close()
	}

	// інline-кнопки для адміна: взяти в роботу / відхилити
	// у data кнопок передаємо ID клієнта
	adminMarkup := &tb.ReplyMarkup{}
	acceptBtn := btnAccept
	acceptBtn.Data = strconv.FormatInt(sender.ID, 10)
	rejectBtn := btnReject
	rejectBtn.Data = strconv.FormatInt(sender.ID, 10)
	adminMarkup.Inline(adminMarkup.Row(acceptBtn, rejectBtn))

	// надсилаємо заявку в особисті повідомлення адміну разом з кнопками
	if _, err := bot.Send(tb.ChatID(adminID), text, adminMarkup); err != nil {
		log.Println("Не вдалося надіслати заявку адміну:", err)
	}
}

// replyHandler дозволяє адміну відповісти клієнту: /reply <userID> <текст>
// Бот може писати користувачу, бо той уже запустив бота під час оформлення заявки
func replyHandler(c tb.Context) error {
	// команда доступна лише адміну
	if c.Sender().ID != adminID {
		return c.Send("У вас немає прав для цієї команди.")
	}

	// Payload команди: "/reply 123 Привіт!" → "123 Привіт!"
	parts := strings.SplitN(c.Message().Payload, " ", 2)
	if len(parts) != 2 {
		return c.Send("Використання: /reply <userID> <текст>")
	}

	// читаємо ID клієнта (він вказаний у повідомленні із заявкою)
	userID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return c.Send("Некоректний ID. Використання: /reply <userID> <текст>")
	}

	// надсилаємо текст клієнту в особисті повідомлення
	if _, err := bot.Send(tb.ChatID(userID), parts[1]); err != nil {
		return c.Send("Не вдалося надіслати повідомлення: " + err.Error())
	}

	return c.Send("✅ Повідомлення надіслано клієнту.")
}

// aboutHandler показує резюме розробника (кнопка "Про мене" та команда /about)
func aboutHandler(c tb.Context) error {
	return c.Send(`👨‍💻 Про мене / Резюме

Привіт! Я Дмитро — розробник на Go.
Я роблю якісно: чистий код, стабільна робота і здача проєктів у строк.

🤖 Telegram-боти — прийом замовлень, сповіщення, інтеграції з API
🌐 Веб-сайти та панелі керування — моніторинг у реальному часі. Також можу зробити вебсайт на HTML, CSS і JavaScript за вашим бажанням.
⚙️ Утиліти та .exe-інструменти — автоматизація й обробка даних

Досвід: 2 роки програмування у Vibe Code
Контакти: @Pdeloso

Хочеш замовити щось подібне? Обери «Замовити розробку» в меню!`)
}

// supportHandler показує контакти підтримки (кнопка "Підтримка" та команда /support)
func supportHandler(c tb.Context) error {
	return c.Send(`🆘 Підтримка

Маєш питання або щось не працює? Напиши мені напряму:
@Pdeloso

Або обери «Замовити розробку» в меню — обговоримо деталі!`)
}

// helpHandler показує список усіх команд бота (команда /help)
func helpHandler(c tb.Context) error {
	return c.Send(`📖 Команди бота:

/start — головне меню
/about — про мене (резюме)
/support — підтримка
/lol — жарт 😄
/reply — відповісти клієнту (лише для адміна)

Або скористайся кнопками в меню нижче.`, mainMenu)
}

// jokes — список жартів для команди з жартами (можеш доповнювати своїми)
var jokes = []string{
	"— Докторе, у мене провали в пам'яті! — А які саме провали? 😄",
	"Чому програмісти плутають Різдво і Хеловін? Бо Oct 31 == Dec 25 😄",
	"Зустрічаються два програмісти. «Як життя?» — «Норм, тільки знайшов баг у коді, який писав минулого року» 😄",
	"— Мам, я здав сесію! — А що ти здав? — Та все з білета... крім самого білета 😄",
	"Програміст до лікаря: «Докторе, я бачу галюцинації!» — «Ну і що ви бачите?» — «Нульові покажчики» 😄",
	"Програміст не лінивий — він просто автоматизує лінь 😄",
	"Чому програмісти не довіряють атомам? Бо вони все роблять самі 😄",
	"— Ти бачив мій код? — Так, і я все ще в шоці 😄",
	"Програміст: «Це не баг, це фіча» 😄",
	"Щоб стати senior-програмістом, достатньо сказати: «Працює на моїй машині» 😄",
}

// likeHandler відповідає випадковим жартом на команди /lol, /like67ok та /смішнявка
func likeHandler(c tb.Context) error {
	// випадково обираємо один із жартів (генератор уже автоматично ініціалізований)
	joke := jokes[rand.Intn(len(jokes))]
	return c.Send(joke)
}
