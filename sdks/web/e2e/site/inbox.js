import { Rezify } from "/dist/index.js";
import { defineRezifyInbox } from "/dist/inbox-element.js";
// The test sets window.rezifyConfig before the page loads.
const rezify = new Rezify(window.rezifyConfig);
document.querySelector("rezify-inbox").rezify = rezify; // before it is defined
defineRezifyInbox();
defineRezifyInbox();
window.rezify = rezify;
window.rezifyReady = true;
