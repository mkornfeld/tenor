import Mathlib

/-- Built with the image so a broken Mathlib install fails the image build. -/
theorem tenorCheck_add_comm (a b : ℕ) : a + b = b + a := Nat.add_comm a b
