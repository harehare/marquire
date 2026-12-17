import "@testing-library/jest-dom/vitest";

// jsdom does not lay anything out.
Element.prototype.scrollIntoView = () => {};
window.scrollTo = () => {};

// jsdom has no modal <dialog>: open it in place.
HTMLDialogElement.prototype.showModal ??= function showModal(this: HTMLDialogElement) { this.setAttribute("open", ""); };
HTMLDialogElement.prototype.close ??= function close(this: HTMLDialogElement) { this.removeAttribute("open"); };
