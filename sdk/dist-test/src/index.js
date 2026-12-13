const DEFAULT_BASE_URL = "http://127.0.0.1:8088";
const pullRequestUrlPattern = /^https:\/\/github\.com\/[^/]+\/[^/]+\/pull\/[1-9][0-9]*$/;
const openJobPattern = /^open-[0-9a-f]{24}$/;
export class VeriforgeApiError extends Error {
    status;
    code;
    body;
    constructor(status, message, body, code) {
        super(message);
        this.name = "VeriforgeApiError";
        this.status = status;
        this.code = code;
        this.body = body;
    }
}
export class VeriforgeClient {
    baseUrl;
    fetchImpl;
    constructor(options = {}) {
        const rawBaseUrl = options.baseUrl ?? DEFAULT_BASE_URL;
        if (rawBaseUrl.includes("?") || rawBaseUrl.includes("#")) {
            throw new TypeError("baseUrl must not include a query or fragment");
        }
        const parsedBaseUrl = new URL(rawBaseUrl);
        if (parsedBaseUrl.protocol !== "http:" && parsedBaseUrl.protocol !== "https:") {
            throw new TypeError("baseUrl must use http or https");
        }
        if (parsedBaseUrl.username || parsedBaseUrl.password) {
            throw new TypeError("baseUrl must not include credentials");
        }
        this.baseUrl = parsedBaseUrl.toString().replace(/\/+$/, "");
        const customFetch = options.fetch;
        this.fetchImpl = customFetch
            ? (input, init) => customFetch(input, init)
            : (input, init) => fetch(input, init);
    }
    async submitPullRequestReview(pullRequestUrl, options = {}) {
        if (!pullRequestUrlPattern.test(pullRequestUrl)) {
            throw new TypeError("pullRequestUrl must be a public github.com pull request URL without a query or fragment");
        }
        return this.submitReview({ pull_request_url: pullRequestUrl, ...requestOptions(options) });
    }
    async submitDiffReview(diff, options = {}) {
        if (!diff) {
            throw new TypeError("diff must not be empty");
        }
        return this.submitReview({ diff, ...requestOptions(options) });
    }
    async getOpenReview(jobId) {
        if (!openJobPattern.test(jobId)) {
            throw new TypeError("jobId must be an open review job id");
        }
        return this.request(`/v1/open/reviews/${encodeURIComponent(jobId)}`);
    }
    async submitReview(body) {
        return this.request("/v1/open/reviews", {
            method: "POST",
            body: JSON.stringify(body),
        });
    }
    async request(path, init = {}) {
        const headers = new Headers(init.headers);
        headers.set("accept", "application/json");
        if (init.body && !headers.has("content-type")) {
            headers.set("content-type", "application/json");
        }
        const response = await this.fetchImpl(new URL(path.replace(/^\/+/, ""), `${this.baseUrl}/`), {
            ...init,
            headers,
        });
        const text = await response.text();
        const body = parseJson(text);
        if (!response.ok) {
            throw apiError(response.status, body, text);
        }
        return body;
    }
}
function requestOptions(options) {
    const out = {};
    if (options.mode !== undefined) {
        if (options.mode !== "review" && options.mode !== "security" && options.mode !== "qa") {
            throw new TypeError("mode must be review, security, or qa");
        }
        out.mode = options.mode;
    }
    if (options.wait !== undefined) {
        out.wait = options.wait;
    }
    if (options.waitSeconds !== undefined) {
        if (!Number.isInteger(options.waitSeconds) || options.waitSeconds < 1 || options.waitSeconds > 900) {
            throw new TypeError("waitSeconds must be an integer from 1 through 900");
        }
        out.wait_seconds = options.waitSeconds;
    }
    return out;
}
function parseJson(text) {
    if (!text) {
        return undefined;
    }
    try {
        return JSON.parse(text);
    }
    catch {
        return text;
    }
}
function apiError(status, body, text) {
    if (typeof body === "object" && body !== null) {
        const errorBody = body.error;
        if (errorBody) {
            const detail = errorBody.message ?? errorBody.code;
            const message = detail ? `Veriforge API error ${status}: ${detail}` : `Veriforge API error ${status}`;
            return new VeriforgeApiError(status, message, body, errorBody.code);
        }
    }
    const detail = text || undefined;
    return new VeriforgeApiError(status, `Veriforge API error ${status}${detail ? `: ${detail}` : ""}`, body);
}
