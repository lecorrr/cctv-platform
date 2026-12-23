/** Makes an element. Text goes in as text and never as HTML, so nothing that a device sends can become part of the page. */
export function h(tag, properties = {}, ...children) {
    const element = document.createElement(tag);
    const { class: classes, data, aria, ...rest } = properties;
    if (classes)
        element.className = classes;
    Object.assign(element.dataset, data);
    for (const [name, value] of Object.entries(aria ?? {}))
        element.setAttribute(`aria-${name}`, value);
    Object.assign(element, rest);
    fill(element, ...children);
    return element;
}
/** Puts the children in the place of whatever the element had. */
export function fill(element, ...children) {
    element.replaceChildren(...children.filter((child) => child !== undefined && child !== false));
}
/** A field with its label, and a line that explains it. */
export function field(label, control, hint) {
    return h("label", { class: "field" }, h("span", {}, label), control, hint !== undefined && h("small", {}, hint));
}
export function options(values, names) {
    return values.map((value) => h("option", { value }, names[value]));
}
/**
 * A plate as it is on the car. With another one beside it, the characters that differ are marked: whoever has to decide
 * whether AT4I7OMX is AT4170MX looks at exactly these.
 */
export function plate(text, compared = text) {
    const parts = /^([A-Z]{2})(\d{4})([A-Z]{2})$/.exec(compared) ? [2, 6] : [];
    const characters = [...text].flatMap((character, i) => {
        const shown = text.length === compared.length && character !== compared[i] ? h("mark", {}, character) : character;
        return parts.includes(i) ? [" ", shown] : [shown];
    });
    return h("span", { class: "plate" }, h("span", { class: "plate-text", aria: { label: text }, role: "img" }, ...characters));
}
