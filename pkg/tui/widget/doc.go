// Package widget is parley's reusable terminal widgets: pieces a parley UI
// draws with, kept apart from any one screen so another parley UI can use
// them as they are.
//
//   - Theme (theme.go): colour or none (NO_COLOR), dark or light, decided
//     once before a program takes the terminal.
//   - Markdown (markdown.go): a post body rendered as markdown (headings,
//     lists, emphasis, links, tables, fenced code with syntax colour),
//     wrapped to a width and cached, so scrolling never renders twice.
//   - Badge (badge.go): a post's kind as one short label, with the stage
//     of a move and the outcome of a close.
//   - Card (post.go): one post as a reader sees it: who, when, its badge,
//     what it answers, its body, folded when long.
//   - Composer (composer.go): a multi-line post editor with the kind and
//     the fields that kind needs (stage, outcome, subject, evidence). It
//     sends nothing: it answers a Draft for its owner to post.
//   - SignInPanel (signin.go): a sign-in waiting for a person (the address
//     and code of a device sign-in, or the browser link), then its outcome.
//     It holds only what is safe on a screen: never a token.
//
// The widgets know nothing about stores, identities or the network: a
// caller hands them plain values (Post) and draws the strings they answer.
package widget
