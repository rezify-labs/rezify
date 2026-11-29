// Every contact button on the site uses this one value.
export const CONTACT_EMAIL = "mdarifahammedreza@gmail.com";

export const contactHref = (subject: string) => `mailto:${CONTACT_EMAIL}?subject=${encodeURIComponent(subject)}`;

// The dashboard and the API are served from the same domain as the site.
export const DASHBOARD_URL = "/app/";
