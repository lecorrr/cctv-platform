# 16. The operators' page uses nothing that the contract does not promise

Date: 2026-12-23. Status: accepted.

## Context

An operator has to see an alert at once, decide on the video whether it is the right vehicle, and say how it ended.
The API was written so that somebody else can build that page, and an API that nobody has built on has mistakes that
nobody knows. At a site there is no internet, so a page cannot load anything from elsewhere.

## Decision

- The page is written in TypeScript, with types that are generated from the OpenAPI contract. A wrong address, a
  missing parameter or a misspelt field does not compile, and CI generates and compiles again.
- It has no framework and no dependency that reaches the browser. It is a list, a table and some forms. The compiler is
  the only build step, and its output is in the repository like the generated Go code, so the image needs no Node.js:
  `api` has the files in its binary.
- The token of the session stays in the memory of the page. It is in no cookie, so another site cannot use it, and in no
  storage, so a reload signs out.
- That has a price, because neither an event source nor a video element can send a header. The live alerts are read with
  `fetch`: the page goes on behind the last event after a broken line, and gives up a line that has been silent for 40
  seconds. A video is loaded as a whole and then played, which is fine for half a minute.
- Text goes into the page as text and never as HTML, and the content security policy lets nothing run that is not part of
  it.
- A plate looks as it does on the car, and the characters in which the reader's text differs are marked. Whether AT4I70MX
  is AT4170MX is what an operator has to decide, in some seconds.
- The page speaks Ukrainian and English. Both are one type, so a text that is missing in one of them does not compile.

## What the API has learned from it

- A page that asks for the newest 200 alerts loses one that nobody has handled behind 200 that are closed. It asks for
  each state by itself, which the contract already allowed.
- A refusal is an English sentence. Operators see it behind Ukrainian words, because there is no code for the page to
  translate. That is the next change to the contract.

## Not chosen

- **React or Vue:** worth it for many people and many screens. Here it would be the largest part of the page.
- **An address with a token in it** for videos and the stream: it would end up in the logs of the reverse proxy.
