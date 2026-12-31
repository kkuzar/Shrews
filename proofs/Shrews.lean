/-
Proofs about the index of Shrews, for all inputs. `make proofs` checks them.

A proof is about the model in this file, not about the Go code. These connect the two:
* `main` prints the bytes that the model makes for some cases; TestProofVectors compares them with internal/core/uses.go.
* TestModel* in internal/core compares the real program with simple models on random cases.

Not in the model: SQLite, Zoekt, tree-sitter, the disk, and numbers of more than 64 bits.
-/
namespace Shrews

/-! ## 1. uses.go: `decode` gives back what `encode` packed -/

/-- binary.AppendUvarint -/
def put (n : Nat) : List Nat := if n < 128 then [n] else (n % 128 + 128) :: put (n / 128)
termination_by n
decreasing_by omega

/-- binary.Uvarint: the number, and the bytes after it -/
def get : List Nat → Option (Nat × List Nat)
  | [] => none
  | b :: bs => if b < 128 then some (b, bs) else (get bs).map fun (v, r) => (b - 128 + 128 * v, r)

theorem get_put (n : Nat) (r : List Nat) : get (put n ++ r) = some (n, r) := by
  induction n using put.induct with
  | case1 n h => rw [put]; simp [h, get]
  | case2 n h ih =>
    rw [put]
    have : ¬ (n % 128 + 128 < 128) := by omega
    simp only [h, ite_false, List.cons_append, get, this, ih, Option.map_some]
    congr 2
    omega

/-- Each number has one byte below 128, so `use.n` can count the lines without unpacking them. -/
theorem count_put (n : Nat) : (put n).countP (· < 128) = 1 := by
  induction n using put.induct with
  | case1 n h => rw [put]; simp [h]
  | case2 n h ih =>
    rw [put]
    have : ¬ (n % 128 + 128 < 128) := by omega
    simp [h, ih]

theorem put_byte (n : Nat) : ∀ b ∈ put n, b < 256 := by
  induction n using put.induct with
  | case1 n h => rw [put]; simp [h]; omega
  | case2 n h ih => rw [put]; simp only [h, ite_false, List.mem_cons]; rintro b (rfl | hb); omega; exact ih b hb

theorem put_len (n : Nat) : 1 ≤ (put n).length := by rw [put]; split <;> simp

/-- packLines -/
def pack : Nat → List Nat → List Nat
  | _, [] => []
  | last, l :: ls => put (l - last) ++ pack l ls

/-- use.lines. The Go loop ends when no byte is left; `fuel` is a limit of its steps. -/
def unpack : Nat → Nat → List Nat → List Nat
  | 0, _, _ => []
  | fuel + 1, last, b => match get b with
    | none => []
    | some (d, r) => (last + d) :: unpack fuel (last + d) r

/-- The lines go up, or stay. -/
def Up : Nat → List Nat → Prop
  | _, [] => True
  | a, l :: ls => a ≤ l ∧ Up l ls

theorem unpack_pack (ls : List Nat) : ∀ last fuel, Up last ls → ls.length ≤ fuel → unpack fuel last (pack last ls) = ls := by
  induction ls with
  | nil => intro _ fuel _ _; cases fuel <;> simp [pack, unpack, get]
  | cons l ls ih =>
    intro last fuel up hf
    cases fuel with
    | zero => simp at hf
    | succ fuel =>
      have h : last + (l - last) = l := by have := up.1; omega
      simp only [pack, unpack, get_put, h]
      rw [ih l fuel up.2 (by simpa using hf)]

theorem count_pack (ls : List Nat) : ∀ last, (pack last ls).countP (· < 128) = ls.length := by
  induction ls with
  | nil => intro _; simp [pack]
  | cons l ls ih => intro last; simp only [pack, List.countP_append, count_put, ih, List.length_cons]; omega

/-- As many steps as bytes are enough. -/
theorem pack_len (ls : List Nat) (last : Nat) : ls.length ≤ (pack last ls).length := by
  rw [← count_pack ls last]; exact List.countP_le_length

theorem lines_ok (ls : List Nat) (up : Up 0 ls) : unpack (pack 0 ls).length 0 (pack 0 ls) = ls :=
  unpack_pack ls 0 _ up (pack_len ls 0)

/-- appendBytes and nextBytes -/
def putB (v : List Nat) : List Nat := put v.length ++ v
def getB (b : List Nat) : Option (List Nat × List Nat) := (get b).map fun (n, r) => (r.take n, r.drop n)

theorem getB_putB (v r : List Nat) : getB (putB v ++ r) = some (v, r) := by
  simp [getB, putB, get_put]

/-- key = 2 * the place of the definition + 1 for a call -/
structure Use where
  file : Nat
  key : Nat
  lines : List Nat
deriving DecidableEq

theorem key_ok (d : Nat) (call : Bool) : (2 * d + call.toNat) / 2 = d ∧ ((2 * d + call.toNat) % 2 = 1 ↔ call = true) := by
  cases call <;> simp <;> omega

def encUses : Nat → List Use → List Nat
  | _, [] => []
  | last, u :: us => put (u.file - last) ++ (put u.key ++ (putB u.lines ++ encUses u.file us))

def decUses : Nat → Nat → List Nat → List Use
  | 0, _, _ => []
  | fuel + 1, last, b => match get b with
    | none => []
    | some (d, b) => match get b with
      | none => []
      | some (k, b) => match getB b with
        | none => []
        | some (ls, b) => ⟨last + d, k, ls⟩ :: decUses fuel (last + d) b

theorem dec_encUses (us : List Use) : ∀ last fuel, Up last (us.map (·.file)) → us.length ≤ fuel → decUses fuel last (encUses last us) = us := by
  induction us with
  | nil => intro _ fuel _ _; cases fuel <;> simp [encUses, decUses, get]
  | cons u us ih =>
    intro last fuel up hf
    cases fuel with
    | zero => simp at hf
    | succ fuel =>
      have h : last + (u.file - last) = u.file := by have : last ≤ u.file := up.1; omega
      simp only [encUses, decUses, get_put, getB_putB, h]
      rw [ih u.file fuel up.2 (by simpa using hf)]

theorem encUses_len (us : List Use) : ∀ last, us.length ≤ (encUses last us).length := by
  induction us with
  | nil => intro _; simp
  | cons u us ih => intro last; have := ih u.file; have := put_len u.key; simp only [encUses, List.length_append, List.length_cons]; omega

/-- A block: each name one time, with its uses in the order of the files. -/
abbrev Group := List Nat × List Use

def encode : List Group → List Nat
  | [] => []
  | g :: gs => putB g.1 ++ (putB (encUses 0 g.2) ++ encode gs)

def decode : Nat → List Nat → List Group
  | 0, _ => []
  | fuel + 1, b => match getB b with
    | none => []
    | some (name, b) => match getB b with
      | none => []
      | some (e, b) => (name, decUses e.length 0 e) :: decode fuel b

theorem dec_enc (gs : List Group) : ∀ fuel, (∀ g ∈ gs, Up 0 (g.2.map (·.file))) → gs.length ≤ fuel → decode fuel (encode gs) = gs := by
  induction gs with
  | nil => intro fuel _ _; cases fuel <;> simp [encode, decode, getB, get]
  | cons g gs ih =>
    intro fuel up hf
    cases fuel with
    | zero => simp at hf
    | succ fuel =>
      simp only [encode, decode, getB_putB]
      rw [ih fuel (fun g hg => up g (List.mem_cons_of_mem _ hg)) (by simpa using hf),
        dec_encUses g.2 0 _ (up g List.mem_cons_self) (encUses_len g.2 0)]

theorem encode_len (gs : List Group) : gs.length ≤ (encode gs).length := by
  induction gs with
  | nil => simp
  | cons g gs ih => have := put_len g.1.length; simp only [encode, putB, List.length_append, List.length_cons]; omega

/-- **No use is lost or changed**, for all names, files, definitions and lines. -/
theorem decode_encode (gs : List Group) (up : ∀ g ∈ gs, Up 0 (g.2.map (·.file))) : decode (encode gs).length (encode gs) = gs :=
  dec_enc gs _ up (encode_len gs)

/-! ## 2. uses.go: `Index.uses` reads one block of a segment, and that is enough -/

/-- The SQL of `Index.uses`: the last block whose first name is not after x. The names have the order of their bytes. -/
def pick {α : Type} (x : Nat) (bs : List (List (Nat × α))) : List (Nat × α) :=
  ((bs.filter fun b => b.head?.any (·.1 ≤ x)).getLast?).getD []

theorem pick_ok {α : Type} (x : Nat) (bs : List (List (Nat × α))) (full : ∀ b ∈ bs, b ≠ [])
    (sorted : bs.flatten.Pairwise (·.1 < ·.1)) : (pick x bs).filter (·.1 = x) = bs.flatten.filter (·.1 = x) := by
  induction bs with
  | nil => simp [pick]
  | cons b bs ih =>
    rw [List.flatten_cons, List.pairwise_append] at sorted
    obtain ⟨sb, ss, sx⟩ := sorted
    have ih := ih (fun c hc => full c (List.mem_cons_of_mem _ hc)) ss
    obtain ⟨e, es, rfl⟩ := List.exists_cons_of_ne_nil (full b List.mem_cons_self)
    rw [List.flatten_cons, List.filter_append]
    by_cases h : (bs.filter fun b => b.head?.any (·.1 ≤ x)) = []
    · -- all later blocks start after x
      have none : bs.flatten.filter (·.1 = x) = [] := by rw [← ih]; simp [pick, h]
      rw [none, List.append_nil]
      by_cases hb : e.1 ≤ x
      · simp [pick, h, hb]
      · have : (e :: es).filter (·.1 = x) = [] := by
          rw [List.filter_eq_nil_iff]
          intro a ha
          rcases List.mem_cons.1 ha with rfl | ha
          · simp; omega
          · have := (List.pairwise_cons.1 sb).1 a ha; simp; omega
        rw [this]; simp [pick, h, hb]
    · -- a later block starts at or before x, so this one ends before x
      obtain ⟨c, hc⟩ := List.exists_mem_of_ne_nil _ h
      obtain ⟨hc, hx⟩ := List.mem_filter.1 hc
      obtain ⟨f, fs, rfl⟩ := List.exists_cons_of_ne_nil (full c (List.mem_cons_of_mem _ hc))
      have hx : f.1 ≤ x := by simpa using hx
      have : (e :: es).filter (·.1 = x) = [] := by
        rw [List.filter_eq_nil_iff]
        intro a ha
        have := sx a ha f (List.mem_flatten.2 ⟨_, hc, List.mem_cons_self⟩)
        simp; omega
      rw [this, List.nil_append, ← ih]
      congr 1
      simp only [pick, List.filter_cons]
      split
      · rw [List.getLast?_cons, List.getLast?_eq_some_getLast h]; rfl
      · rfl

/-! ## 3. words.go: two databases, and a stop at any moment -/

/-- The main database names a file with words and the number of its last change. `work` is the change of the process with the lock. -/
structure State where
  file : Nat
  n : Nat
  main : Nat                          -- the content of the main database
  disk : Nat → Option (Nat × Nat)     -- each file with words: its number and its content
  work : Option (Nat × Nat × Nat)     -- the words are saved, the main database is not: file, number, content

def set (d : Nat → Option (Nat × Nat)) (f : Nat) (v : Option (Nat × Nat)) : Nat → Option (Nat × Nat) :=
  fun g => if g = f then v else d g

/-- Each step is one commit, one deleted file, or the end of the process. -/
inductive Step : State → State → Prop
  /-- a change of the words that `Index.words` accepts -/
  | words (s : State) (c : Nat) : s.work = none → s.disk s.file = some (s.n, s.main) →
      Step s { s with disk := set s.disk s.file (some (s.n + 1, c)), work := some (s.file, s.n + 1, c) }
  /-- a new file, when the words are lost -/
  | fresh (s : State) (f c : Nat) : s.work = none → f ≠ s.file →
      Step s { s with disk := set s.disk f (some (1, c)), work := some (f, 1, c) }
  /-- the commit of the main database -/
  | commit (s : State) (f n c : Nat) : s.work = some (f, n, c) → Step s { s with file := f, n := n, main := c, work := none }
  /-- Ctrl+C, kill or a crash -/
  | stop (s : State) : Step s { s with work := none }
  /-- dropWords, or a person deletes a file -/
  | drop (s : State) (f : Nat) : s.work = none → Step s { s with disk := set s.disk f none }

inductive Reach (s₀ : State) : State → Prop
  | start : Reach s₀ s₀
  | step {s t : State} : Reach s₀ s → Step s t → Reach s₀ t

/-- Words with the right number have the content of the main database. -/
def Good (s : State) : Prop :=
  (∀ c, s.disk s.file = some (s.n, c) → c = s.main) ∧ ∀ f n c, s.work = some (f, n, c) → s.disk f = some (n, c)

theorem step_good {s t : State} (g : Good s) (st : Step s t) : Good t := by
  obtain ⟨g, w⟩ := g
  cases st with
  | words c hw hd => constructor <;> simp [set]
  | fresh f c hw hf =>
    constructor
    · intro c' h; simp only [set, ite_eq_right (Ne.symm hf)] at h; exact g c' h
    · simp [set]
  | commit f n c hw => constructor <;> simp [w f n c hw]
  | stop => exact ⟨g, by simp⟩
  | drop f hw =>
    constructor
    · intro c h; simp only [set] at h; split at h
      · cases h
      · exact g c h
    · simp [hw]

/-- **`find` never uses words of a different state**, after any number of changes, stops and deleted files.
In the first state there are no words. -/
theorem words_ok (s₀ s : State) (empty : ∀ f, s₀.disk f = none) (idle : s₀.work = none) (r : Reach s₀ s) :
    ∀ c, s.disk s.file = some (s.n, c) → c = s.main :=
  And.left <| show Good s by
    induction r with
    | start => exact ⟨by simp [empty], by simp [idle]⟩
    | step _ st ih => exact step_good ih st

/-! ## 4. layer.go: an answer about another branch or a worktree is the answer of a checkout -/

/-- `views`: the files of the branch or worktree that differ, and the main folder without them. -/
def joined {Path Text : Type} (disk branch : Path → Option Text) (hidden : Path → Bool) : Path → Option Text :=
  fun p => if hidden p then branch p else disk p

/-- It is right when `hidden` has all files that differ. More of them do no harm. -/
theorem joined_ok {Path Text : Type} (disk branch : Path → Option Text) (hidden : Path → Bool)
    (all : ∀ p, disk p ≠ branch p → hidden p = true) : joined disk branch hidden = branch := by
  funext p
  by_cases h : hidden p = true
  · simp [joined, h]
  · simp only [joined, h]
    exact Classical.byContradiction fun d => h (all p d)

/-- The rule of `findIn` and the views: leave files out before a limit. After a limit, the good answers can be gone already. -/
theorem limit_first : ∃ (l : List Nat) (ok : Nat → Bool), (l.filter ok).take 1 ≠ (l.take 1).filter ok :=
  ⟨[0, 1], (· == 1), by decide⟩

/-! ## The bytes for the Go test -/

def cases : List (List Group) := [
  [],
  [([97], [⟨1, 0, pack 0 [1]⟩])],
  [([97], [⟨1, 3, pack 0 [1, 1, 2, 130]⟩, ⟨1, 4, pack 0 [127, 255]⟩, ⟨300, 401, pack 0 [128, 20000]⟩]), ([97, 98], [⟨7, 0, pack 0 [0]⟩])],
  [([90], [⟨2 ^ 40, 1, pack 0 [2 ^ 21]⟩]), ([95], [⟨5, 2 ^ 14, pack 0 [3]⟩, ⟨5 + 2 ^ 14, 255, pack 0 [16383, 16384, 2 ^ 31]⟩]),
    (List.replicate 130 122, [⟨127, 256, pack 0 (List.range 140)⟩])]]

/-- One line for each case: the uses as name:file:key:lines, then the bytes. -/
def showCase (gs : List Group) : String :=
  let nums (l : List Nat) := ",".intercalate (l.map toString)
  " ".intercalate (gs.flatMap fun g => g.2.map fun u => s!"{nums g.1}:{u.file}:{u.key}:{nums (unpack u.lines.length 0 u.lines)}")
    ++ " = " ++ nums (encode gs)

end Shrews

def main : IO Unit := do
  for c in Shrews.cases do
    IO.println (Shrews.showCase c)
