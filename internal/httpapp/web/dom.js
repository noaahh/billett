// h builds an element: h("button.btn.primary", { onclick, type: "button" }, "Confirm").
// Text children are set as text, never parsed as HTML, so journey data from
// receipts cannot inject markup.
export function h(selector, attributes = {}, ...children) {
  const [head, ...classes] = selector.split(".");
  const [tag, id] = head.split("#");
  const element = document.createElement(tag || "div");
  if (id) element.id = id;
  if (classes.length) element.className = classes.join(" ");
  if (attributes === null || typeof attributes !== "object" || attributes instanceof Node || Array.isArray(attributes)) {
    children.unshift(attributes);
    attributes = {};
  }
  for (const [name, value] of Object.entries(attributes)) {
    if (value === undefined || value === null || value === false) continue;
    if (name.startsWith("on") && typeof value === "function") {
      element.addEventListener(name.slice(2), value);
    } else if (name === "class") {
      element.className = [element.className, value].filter(Boolean).join(" ");
    } else if (name === "dataset") {
      Object.assign(element.dataset, value);
    } else if (name === "style" && typeof value === "object") {
      for (const [property, propertyValue] of Object.entries(value)) element.style.setProperty(property, propertyValue);
    } else if (name in element && typeof value !== "string") {
      element[name] = value;
    } else {
      element.setAttribute(name, value === true ? "" : value);
    }
  }
  append(element, children);
  return element;
}

function append(element, children) {
  for (const child of children.flat(Infinity)) {
    if (child === null || child === undefined || child === false || child === "") continue;
    element.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
}

// fill replaces an element's children, skipping empty ones as h does.
export function fill(element, ...children) {
  element.replaceChildren();
  append(element, children);
}

export function kbd(key) {
  return h("kbd", key);
}

// svg builds an SVG element; h cannot, since SVG needs its namespace.
export function svg(tag, attributes = {}, ...children) {
  const element = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, value] of Object.entries(attributes)) {
    if (value !== undefined && value !== null) element.setAttribute(name, value);
  }
  for (const child of children.flat()) if (child) element.append(child);
  return element;
}

// keepFocus re-renders without losing the field being typed in: inputs that
// carry data-focus-key get focus and caret back when the new DOM has the same
// key.
export function keepFocus(render) {
  const active = document.activeElement;
  const key = active?.dataset?.focusKey;
  const selection = key && "selectionStart" in active ? [active.selectionStart, active.selectionEnd] : null;
  render();
  if (!key) return;
  const next = document.querySelector(`[data-focus-key="${CSS.escape(key)}"]`);
  if (!next || next === active) return;
  next.focus({ preventScroll: true });
  if (selection && "setSelectionRange" in next) {
    try {
      next.setSelectionRange(...selection);
    } catch (_error) {
      // Time inputs have no caret to restore.
    }
  }
}
