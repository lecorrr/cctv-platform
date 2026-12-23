const plural = { uk: new Intl.PluralRules("uk"), en: new Intl.PluralRules("en") };
const uk = {
    title: "Відеоспостереження",
    otherLanguage: "English",
    signIn: "Увійти",
    signOut: "Вийти",
    login: "Логін",
    password: "Пароль",
    wrongPassword: "Логін або пароль неправильний. Після п'яти помилок вхід закривається на 15 хвилин.",
    sessionEnded: "Сеанс закінчився. Увійдіть ще раз.",
    unreachable: "Сервер не відповідає. Перевірте з'єднання і спробуйте ще раз.",
    refused: (detail) => `Сервер відмовив: ${detail}`,
    nothingHere: "Ця сторінка показує тривоги й камери, а ваша роль їх не бачить. Журнал аудиту читають через API.",
    roles: { operator: "оператор", analyst: "аналітик", supervisor: "старший зміни", auditor: "аудитор" },
    tabs: { alerts: "Тривоги", search: "Пошук", watchlist: "Розшук", cameras: "Камери" },
    live: "Наживо",
    connecting: "З'єднуюсь",
    lost: (since) => `Немає зв'язку з ${since}, з'єднуюсь знову`,
    groups: { new: "Нові", acknowledged: "У роботі", closed: "Закриті" },
    noNewAlerts: "Нових тривог немає. Щойно камера побачить номер із розшуку, він з'явиться тут.",
    chooseAlert: "Виберіть тривогу, щоб побачити подробиці й відео.",
    backToList: "До списку",
    high: "Терміново",
    sightings: (n) => `${n} ${{ zero: "", one: "раз", two: "", few: "рази", many: "разів", other: "разу" }[plural.uk.select(n)]}`,
    readAs: "Прочитано камерою",
    lookalike: "Номер відрізняється від розшукуваного лише схожими символами. Звірте його на відео.",
    reason: "Причина розшуку",
    camera: "Камера",
    firstSeen: "Уперше",
    lastSeen: "Востаннє",
    seen: "Бачили",
    playVideo: "Показати відео",
    videoIsLogged: "Кожен перегляд записується в журнал аудиту.",
    videoPending: "Відео з'явиться приблизно за пів хвилини.",
    videoMissing: "Камера в цей час не записувалась, тому відео немає.",
    noVideo: "Ця камера не має відео.",
    loading: "Завантажую",
    take: "Взяти в роботу",
    takenBy: (login, time) => `У роботі з ${time}, ${login}`,
    outcomeQuestion: "Чим закінчилось?",
    outcomes: { confirmed: "Підтвердилось", false_match: "Це інший автомобіль", no_action: "Дій не потрібно" },
    note: "Примітка",
    close: "Закрити тривогу",
    closedBy: (login, time) => `Закрито ${time}, ${login}`,
    plate: "Номер",
    plateHint: "* замінює будь-які символи, ? один",
    match: "Збіг",
    matches: { similar: "схожі, також неправильно прочитані", exact: "точно такий", pattern: "за шаблоном" },
    period: "Період",
    periods: { hour: "остання година", day: "остання доба", week: "останній тиждень", month: "останній місяць" },
    allCameras: "усі камери",
    searchReason: "Підстава",
    reasonHint: "Щонайменше 10 символів. Запишеться в журнал аудиту разом із пошуком.",
    search: "Шукати",
    found: (n, more) => (more ? `Показано ${n}, є ще` : `Знайдено ${n}`),
    nothingFound: "Нічого не знайдено. Спробуйте довший період або схожі номери.",
    more: "Показати ще",
    time: "Час",
    vehicle: "Тип",
    colour: "Колір",
    recording: "Запис",
    playRecording: "Показати",
    recordingOf: (camera, time) => `${camera}, ${time}`,
    dismiss: "Закрити",
    notRead: "не прочитано",
    classes: { car: "легковий", suv: "позашляховик", van: "фургон", truck: "вантажівка", bus: "автобус", motorcycle: "мотоцикл" },
    colours: {
        white: "білий", black: "чорний", grey: "сірий", silver: "сріблястий", red: "червоний", blue: "синій", green: "зелений",
        yellow: "жовтий", brown: "коричневий",
    },
    addPlate: "Додати в розшук",
    added: (plate) => `${plate} додано в розшук.`,
    noPlates: "У розшуку немає жодного номера.",
    addedBy: "Хто додав",
    centre: "центр",
    remove: "Прибрати",
    removeQuestion: (plate) => `Прибрати ${plate} з розшуку? Нових тривог на нього не буде.`,
    group: "Група",
    video: "Відео",
    recordedSince: (time) => `записується з ${time}`,
    offlineSince: (time) => `не записується з ${time}`,
    unknownSince: (time) => `невідомо з ${time}`,
};
const en = {
    title: "Video surveillance",
    otherLanguage: "Українська",
    signIn: "Sign in",
    signOut: "Sign out",
    login: "Login",
    password: "Password",
    wrongPassword: "The login or the password is wrong. After five mistakes nobody gets in for 15 minutes.",
    sessionEnded: "The session has ended. Sign in again.",
    unreachable: "The server does not answer. Check the connection and try again.",
    refused: (detail) => `The server refused: ${detail}`,
    nothingHere: "This page shows alerts and cameras, which your role does not see. The audit log is read through the API.",
    roles: { operator: "operator", analyst: "analyst", supervisor: "supervisor", auditor: "auditor" },
    tabs: { alerts: "Alerts", search: "Search", watchlist: "Watchlist", cameras: "Cameras" },
    live: "Live",
    connecting: "Connecting",
    lost: (since) => `No connection since ${since}, trying again`,
    groups: { new: "New", acknowledged: "In hand", closed: "Closed" },
    noNewAlerts: "No new alerts. As soon as a camera sees a watched plate, it appears here.",
    chooseAlert: "Choose an alert to see its details and its video.",
    backToList: "Back to the list",
    high: "Urgent",
    sightings: (n) => (n === 1 ? "once" : `${n} times`),
    readAs: "Read by the camera",
    lookalike: "The plate differs from the watched one only in characters that look alike. Compare it with the video.",
    reason: "Why it is watched",
    camera: "Camera",
    firstSeen: "First seen",
    lastSeen: "Last seen",
    seen: "Seen",
    playVideo: "Show the video",
    videoIsLogged: "Every viewing goes into the audit log.",
    videoPending: "The video will be here in about half a minute.",
    videoMissing: "The camera was not recorded at that time, so there is no video.",
    noVideo: "This camera has no video.",
    loading: "Loading",
    take: "Take it",
    takenBy: (login, time) => `In hand since ${time}, ${login}`,
    outcomeQuestion: "How did it end?",
    outcomes: { confirmed: "Confirmed", false_match: "It is another vehicle", no_action: "Nothing to do" },
    note: "Note",
    close: "Close the alert",
    closedBy: (login, time) => `Closed ${time}, ${login}`,
    plate: "Plate",
    plateHint: "* stands for any characters, ? for one",
    match: "Match",
    matches: { similar: "similar, also misread ones", exact: "exactly this one", pattern: "by pattern" },
    period: "Period",
    periods: { hour: "the last hour", day: "the last day", week: "the last week", month: "the last month" },
    allCameras: "all cameras",
    searchReason: "Reason",
    reasonHint: "At least 10 characters. It goes into the audit log with the search.",
    search: "Search",
    found: (n, more) => (more ? `Showing ${n}, there are more` : `Found ${n}`),
    nothingFound: "Nothing found. Try a longer period, or similar plates.",
    more: "Show more",
    time: "Time",
    vehicle: "Type",
    colour: "Colour",
    recording: "Recording",
    playRecording: "Show",
    recordingOf: (camera, time) => `${camera}, ${time}`,
    dismiss: "Close",
    notRead: "not read",
    classes: { car: "car", suv: "SUV", van: "van", truck: "truck", bus: "bus", motorcycle: "motorcycle" },
    colours: {
        white: "white", black: "black", grey: "grey", silver: "silver", red: "red", blue: "blue", green: "green", yellow: "yellow",
        brown: "brown",
    },
    addPlate: "Watch this plate",
    added: (plate) => `${plate} is watched now.`,
    noPlates: "No plate is watched.",
    addedBy: "Added by",
    centre: "centre",
    remove: "Remove",
    removeQuestion: (plate) => `Stop watching ${plate}? There will be no new alerts for it.`,
    group: "Group",
    video: "Video",
    recordedSince: (time) => `recorded since ${time}`,
    offlineSince: (time) => `not recorded since ${time}`,
    unknownSince: (time) => `unknown since ${time}`,
};
const languages = { uk, en };
const remembered = "language";
/** The language that the user chose last, or else that of the browser. */
export function currentLanguage() {
    let chosen = null;
    try {
        chosen = localStorage.getItem(remembered);
    }
    catch { /* a browser that keeps nothing */ }
    if (chosen === "uk" || chosen === "en")
        return chosen;
    return navigator.language.startsWith("en") ? "en" : "uk";
}
export function chooseLanguage(language) {
    try {
        localStorage.setItem(remembered, language);
    }
    catch { /* then only until the next reload */ }
}
export function textsIn(language) {
    return languages[language];
}
/** Times as the operators write them: only the time for today, with the day before that. */
export function clock(language) {
    const locale = language === "uk" ? "uk-UA" : "en-GB";
    const time = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
    const day = new Intl.DateTimeFormat(locale, { day: "2-digit", month: "2-digit", year: "numeric" });
    return (moment) => {
        const at = new Date(moment);
        return at.toDateString() === new Date().toDateString() ? time.format(at) : `${day.format(at)} ${time.format(at)}`;
    };
}
