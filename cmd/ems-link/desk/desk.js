// The practice desk. The server keeps the state; this page shows it and sends
// what a person decides. It acknowledges nothing by itself.

const $ = (id) => document.getElementById(id);
const el = (tag, props = {}, ...children) => {
	const node = document.createElement(tag);
	for (const [k, v] of Object.entries(props)) {
		if (k in node && k !== "list") node[k] = v;
		else node.setAttribute(k, v);
	}
	node.append(...children.flat().filter((c) => c !== null && c !== undefined));
	return node;
};

const STATUS = {
	dispatching: "Sauti looks for a responder",
	assigned: "A responder is on the way",
	on_scene: "A responder is with the patient",
	transporting: "A responder takes the patient to a facility",
	at_facility: "The patient is at the facility",
	closed: "Closed by Sauti",
	merged: "Merged with another emergency",
};
const CATEGORY = { trauma: "Trauma", obstetric: "Obstetric", acute_medical: "Acute medical", poisoning: "Poisoning", other: "Other" };
const AGE = { newborn: "Newborn", under_5: "Under 5", age_5_17: "5 to 17", age_18_59: "18 to 59", age_60_plus: "60 or older", unknown: "Age not known" };
const SURE = {
	landmark: "The caller chose this landmark.",
	fuzzy: "Not certain. Confirm the place by telephone.",
	ward: "Only the ward is known. Somebody must ask for the place.",
};
const UNIT = { standby: "On standby", dispatched: "On its way", on_scene: "With the patient", at_facility: "At the facility", cancelled: "Cancelled" };
const NEXT = { standby: ["dispatched", "Send it now"], dispatched: ["on_scene", "It has arrived"], on_scene: ["at_facility", "It is at the facility"] };
const UNITS = ["TEST-AMB-1", "TEST-AMB-2", "TEST-AMB-3"];
const LOST_AFTER_MS = 6000;

const spoken = (ref) => `${ref.slice(0, 3)} ${ref.slice(3, 6)} ${ref.slice(6)}`;
const clock = (iso) => new Date(iso).toLocaleTimeString("en-GB", { timeZone: "Africa/Kampala" });
const newest = (a, b) => (a && Date.parse(a.occurred_at) > Date.parse(b.occurred_at) ? a : b);

let state = null;
let received = 0; // when state came, on this page's own clock
let selected = null;
let busy = false;
const outcomes = new Map(); // by emergency, so that a late answer stays with its own
let shown = "";
let heard = null;
const drafts = new Map();

/** Puts the messages of the feed and the desk's own answers together, by emergency. */
function emergencies({ messages, sent }) {
	const all = new Map();
	for (const m of messages) {
		const e = all.get(m.reference) ?? { ref: m.reference, requests: new Map(), seen: null };
		all.set(m.reference, e);
		if (m.incident && (e.record?.revision ?? 0) <= m.incident.revision) e.record = m.incident;
		if (m.ambulance_request) e.requests.set(m.ambulance_request.request_id, { id: m.ambulance_request.request_id, at: m.occurred_at, units: new Map() });
		if (m.withdrawal && e.requests.has(m.withdrawal.request_id)) e.requests.get(m.withdrawal.request_id).withdrawn = m.occurred_at;
	}
	for (const m of sent) {
		const e = all.get(m.reference);
		if (!e) continue;
		if (m.acknowledgement) e.seen = m.occurred_at;
		const r = e.requests.get(m.ambulance?.request_id);
		if (!r) continue;
		if (m.ambulance.unit) r.units.set(m.ambulance.unit, newest(r.units.get(m.ambulance.unit), m));
		else r.answer = newest(r.answer, m);
	}
	const rank = (e) => (e.asks ? 0 : e.over ? 3 : e.seen ? 2 : 1);
	return [...all.values()]
		.filter((e) => e.record)
		.map((e) => {
			const over = ["closed", "merged"].includes(e.record.status);
			const asks = [...e.requests.values()].some((r) => !r.answer && !r.withdrawn && r.units.size === 0);
			return { ...e, over, asks, waits: asks || (!e.seen && !over) };
		})
		.sort((a, b) => rank(a) - rank(b) || (a.record.times.t1 < b.record.times.t1 ? -1 : 1));
}

const place = ({ ward, landmark }) => (landmark ? `Near ${landmark.name}, ${ward.name}` : ward.name);

function need(e) {
	if (e.asks) return el("span", { className: "need" }, "Sauti asks for an ambulance");
	if (e.over) return el("span", { className: "muted" }, STATUS[e.record.status]);
	if (!e.seen) return el("span", { className: "need" }, "New. Nobody has seen it");
	return el("span", { className: "muted" }, STATUS[e.record.status]);
}

const severity = (s) => {
	const node = el("span", { className: "sev" }, s[0].toUpperCase() + s.slice(1));
	node.dataset.sev = s;
	return node;
};

function drawList(list, lost) {
	const waits = list.filter((e) => e.waits).length;
	const count = `${waits} ${waits === 1 ? "waits" : "wait"} for you`;
	// Without contact nobody knows whether something waits.
	$("waiting").textContent = lost ? `Not known. When contact was lost: ${waits ? count : "none waited"}.` : list.length === 0 ? "No emergencies." : waits ? `${count}.` : "Nothing waits for you.";
	$("back").textContent = waits ? `All emergencies (${count})` : "All emergencies";
	document.title = `${waits ? `(${waits}) ` : ""}912 practice desk`;
	$("list").replaceChildren(
		...list.map((e) => {
			const b = el(
				"button",
				{ type: "button", className: "item", id: `open-${e.ref}`, onclick: () => open(e.ref) },
				el("strong", {}, spoken(e.ref)),
				el("span", {}, severity(e.record.severity), ` ${CATEGORY[e.record.category]}`),
				el("span", {}, place(e.record.location)),
				need(e),
			);
			b.setAttribute("aria-current", String(e.ref === selected));
			return el("li", {}, b);
		}),
	);
}

const action = (id, label, onclick, primary) => {
	const b = el("button", { type: "button", id, className: primary ? "primary" : "", onclick: () => busy || onclick() }, label);
	b.setAttribute("aria-disabled", String(busy));
	return b;
};

function requestSection(e, r) {
	const say = (kind, text, extra = {}) => decide({ kind, reference: e.ref, request_id: r.id, ...extra }, text);
	const status = r.answer?.ambulance.status;
	const units = [...r.units.values()];
	const active = units.filter((m) => !["cancelled", "at_facility"].includes(m.ambulance.status));
	const box = el("section", { className: !status && !r.withdrawn && units.length === 0 ? "asks" : "" });
	const title = (text) => el("h3", {}, text);
	if (r.withdrawn) {
		box.append(title("Sauti has taken the request back"), el("p", {}, `Since ${clock(r.withdrawn)}. ${active.length ? "You decide what the unit does." : "You need not send an ambulance."}`));
	} else if (!status && units.length === 0) {
		box.append(
			title("Sauti asks for an ambulance"),
			el("p", {}, `Asked at ${clock(r.at)}. The reasons are not agreed yet, so none is shown. You decide.`),
			el("div", { className: "row" }, action(`accept-${r.id}`, "Accept", () => say("accept", "Accepted. Choose a unit."), true), action(`decline-${r.id}`, "Decline", () => say("decline", "Declined. Sauti knows that no ambulance comes."))),
		);
	} else if (status === "declined" && active.length === 0) {
		box.append(title("You declined this request"), el("p", {}, `At ${clock(r.answer.occurred_at)}. You can change your decision.`), action(`accept-${r.id}`, "Accept after all", () => say("accept", "Accepted. Choose a unit.")));
	} else {
		const draft = drafts.get(r.id) ?? { unit: UNITS[0], minutes: "20" };
		drafts.set(r.id, draft);
		box.append(
			title(active.length ? "An ambulance is assigned" : "You accepted. Choose a unit"),
			el(
				"div",
				{ className: "row" },
				el("label", {}, "Unit", el("select", { id: `unit-${r.id}`, value: draft.unit, onchange: (ev) => (draft.unit = ev.target.value) }, UNITS.map((u) => el("option", { value: u, selected: u === draft.unit }, u)))),
				el("label", {}, "Minutes until it arrives", el("input", { id: `min-${r.id}`, type: "number", min: "1", max: "240", inputMode: "numeric", value: draft.minutes, oninput: (ev) => (draft.minutes = ev.target.value) })),
				action(
					`send-${r.id}`,
					active.length ? "Send another unit" : "Send this unit",
					() => {
						const minutes = Number(draft.minutes);
						if (!Number.isInteger(minutes) || minutes < 1 || minutes > 240) return tell(e.ref, "Enter the minutes as a whole number from 1 to 240.", true, `min-${r.id}`);
						say("unit", `${draft.unit} is on its way.`, { unit: draft.unit, status: "dispatched", minutes });
					},
					!active.length,
				),
				active.length ? null : action(`decline-${r.id}`, "Decline after all", () => say("decline", "Declined. Sauti knows that no ambulance comes.")),
			),
		);
	}
	if (units.length) {
		box.append(
			el(
				"ul",
				{ className: "units" },
				units.map((m) => {
					const { unit, status: now, expected_arrival_at: eta } = m.ambulance;
					const next = NEXT[now];
					return el(
						"li",
						{},
						el("span", {}, el("strong", {}, unit), ` ${UNIT[now]} since ${clock(m.occurred_at)}${eta && now === "dispatched" ? `, expected at ${clock(eta)}` : ""}`),
						el(
							"span",
							{ className: "row" },
							next ? action(`next-${r.id}-${unit}`, `${next[1]}`, () => say("unit", `${unit}: ${UNIT[next[0]].toLowerCase()}.`, { unit, status: next[0] })) : null,
							next ? action(`stop-${r.id}-${unit}`, "Cancel this unit", () => say("unit", `${unit} is cancelled.`, { unit, status: "cancelled" })) : null,
						),
					);
				}),
			),
		);
	}
	return box;
}

function drawDetail(e) {
	const outcome = outcomes.get(selected) ?? { text: "", bad: false };
	if (!e) {
		$("detail").replaceChildren(el("h2", { id: "detail-h", tabIndex: -1 }, "Choose an emergency"), el("p", { className: "muted" }, selected ? "Sauti has asked to erase the emergency that was open here." : "Its details and your answers appear here."));
		return;
	}
	const { record } = e;
	const { location } = record;
	const row = (name, ...value) => el("div", {}, el("dt", {}, name), el("dd", {}, ...value));
	const note = (text) => el("span", { className: "muted" }, ` ${text}`);
	$("detail").replaceChildren(
		el("h2", { id: "detail-h", tabIndex: -1 }, `Emergency ${spoken(e.ref)}`),
		el("p", { id: "outcome", tabIndex: -1, className: outcome.bad ? "bad" : "" }, outcome.text),
		el(
			"section",
			{},
			el(
				"dl",
				{},
				row("Urgency", severity(record.severity)),
				row("Kind", CATEGORY[record.category]),
				row("Age", AGE[record.age_band]),
				row("Place", place(location), note(SURE[location.quality])),
				location.landmark ? row("Position", `${location.landmark.lat.toFixed(4)}, ${location.landmark.lon.toFixed(4)}`) : [],
				row("Sauti", record.merged_into ? `${STATUS.merged}: ${spoken(record.merged_into)}` : STATUS[record.status]),
				row("First call", clock(record.times.t1)),
			),
			e.seen ? el("p", { className: "done" }, `Seen at ${clock(e.seen)}`) : e.over ? null : el("div", { className: "row" }, action("seen", "I have seen this emergency", () => decide({ kind: "seen", reference: e.ref }, "Sauti knows that you have seen it."), true)),
		),
		...[...e.requests.values()].map((r) => requestSection(e, r)),
	);
}

/** Draws again only when something has changed, and keeps the focus where it was. */
function draw() {
	// The age grows by itself, also while a request hangs and nothing comes back.
	const age = state ? Date.parse(state.now) - Date.parse(state.as_of) + performance.now() - received : performance.now();
	const lost = age > LOST_AFTER_MS ? (state?.as_of ?? new Date(Date.now() - age).toISOString()) : null;
	const alarm = lost ? `No contact with Sauti since ${clock(lost)}. What you see may be old. Go back to the telephone.` : "";
	if ($("alarm").textContent !== alarm) $("alarm").textContent = alarm;
	if (!state) return;
	$("link").textContent = lost ? "No contact" : `In contact with Sauti. Last read at ${clock(state.as_of)}`;
	$("cut").setAttribute("aria-pressed", String(state.cut));
	$("cut").textContent = state.cut ? "End the lost link" : "Practise a lost link";

	const list = emergencies(state);
	announce(list);
	const now = JSON.stringify([list.map((e) => [e, [...e.requests.values()].map((r) => [r, [...r.units]])]), selected, busy, [...outcomes], Boolean(lost)]);
	if (now === shown) return;
	shown = now;
	const focus = document.activeElement?.id;
	drawList(list, lost);
	drawDetail(list.find((e) => e.ref === selected));
	if (focus && document.activeElement?.id !== focus) ($(focus) ?? $("outcome") ?? $("detail-h"))?.focus({ preventScroll: true });
}

/** Says aloud what is new since the last look, once. */
function announce(list) {
	const facts = new Map();
	for (const e of list) {
		facts.set(e.ref, `New emergency ${spoken(e.ref)}, ${e.record.severity}, ${place(e.record.location)}.`);
		for (const r of e.requests.values()) {
			facts.set(r.id, `Sauti asks for an ambulance for ${spoken(e.ref)}.`);
			if (r.withdrawn) facts.set(`${r.id} back`, `Sauti has taken back the request for ${spoken(e.ref)}.`);
		}
	}
	const fresh = heard ? [...facts].filter(([k]) => !heard.has(k)).map(([, text]) => text) : [];
	heard = new Set([...(heard ?? []), ...facts.keys()]);
	if (fresh.length) $("news").textContent = fresh.join(" ");
}

function open(ref) {
	selected = ref;
	outcomes.delete(ref);
	document.body.dataset.view = "detail";
	draw();
	$("detail-h").focus();
}

/** Shows what became of an answer, at the emergency that it was about. */
function tell(ref, text, bad = false, focus = "outcome") {
	outcomes.set(ref, { text, bad });
	draw();
	$("news").textContent = ref === selected ? text : `${spoken(ref)}: ${text}`;
	if (ref === selected) $(focus)?.focus();
}

async function post(path, body) {
	const res = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal: AbortSignal.timeout(8000) });
	if (!res.ok) throw new Error(String(res.status));
	return res.json();
}

async function decide(decision, done) {
	busy = true;
	draw();
	let answer;
	try {
		answer = await post("api/decide", decision);
	} catch {
		answer = { ok: false, problem: "Nobody confirmed this answer. It may have arrived. Press again, or telephone Sauti." };
	}
	await load();
	busy = false;
	if (!answer.ok) return tell(decision.reference, answer.problem, true);
	tell(decision.reference, answer.request === "withdrawn" ? `${done} But Sauti has taken this request back.` : done);
}

async function load() {
	try {
		const res = await fetch("api/state", { signal: AbortSignal.timeout(4000) });
		if (!res.ok) throw new Error(String(res.status));
		state = await res.json();
		received = performance.now();
	} catch {
		// The age of what is shown says it.
	}
	draw();
}

$("new").onclick = async () => {
	const answer = await post("api/practise", {}).catch(() => ({ ok: false, problem: "No new emergency could be made." }));
	await load();
	if (!answer.ok) $("news").textContent = answer.problem;
};
$("cut").onclick = async () => {
	await post("api/link", { cut: !state?.cut }).catch(() => {});
	await load();
};
$("back").onclick = () => {
	document.body.dataset.view = "list";
	($(`open-${selected}`) ?? $("list-h")).focus();
};

setInterval(draw, 1000);
for (;;) {
	await load();
	await new Promise((resolve) => setTimeout(resolve, 1000));
}
