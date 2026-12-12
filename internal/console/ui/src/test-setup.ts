import "@testing-library/jest-dom/vitest";

// jsdom does not lay anything out.
Element.prototype.scrollIntoView = () => {};
window.scrollTo = () => {};
