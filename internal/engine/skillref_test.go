package engine

import "testing"

func TestExpandSkillRefs(t *testing.T) {
	lookup := func(name string) (string, bool) {
		if name == "demo" {
			return "---\nname: demo\n---\nDo the thing.", true
		}
		return "", false
	}
	cases := []struct{ in, want string }{
		{"use @demo now", "use <skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill> now"},
		{"@demo", "<skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill>"},
		{"@demo @missing stay", "<skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill> @missing stay"},
		{"email me@example.com stays", "email me@example.com stays"},
		{"no refs here", "no refs here"},
		// Trailing sentence punctuation must not become part of the name.
		{"skill @demo.", "skill <skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill>."},
		{"ask about @demo!", "ask about <skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill>!"},
		// Names may contain internal dots; unresolvable names stay verbatim
		// (trailing punctuation is never part of the name).
		{"@my.skill-x.", "@my.skill-x."},
	}
	for _, c := range cases {
		if got := expandSkillRefs(c.in, lookup); got != c.want {
			t.Errorf("expandSkillRefs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}