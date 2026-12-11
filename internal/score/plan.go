package score

// Plan is a validated score plus lookups the engine needs
type Plan struct {
	Score Score
	Hash  string
	index map[string]int
}

// Compile parses and validates source and returns its plan
func Compile(source []byte) (Plan, error) {
	s, err := Parse(source)
	if err != nil {
		return Plan{}, err
	}
	return FromScore(s)
}

// FromScore builds a plan from an already validated score
func FromScore(s Score) (Plan, error) {
	hash, err := Hash(s)
	if err != nil {
		return Plan{}, err
	}
	index := make(map[string]int, len(s.Sections))
	for i, sec := range s.Sections {
		index[sec.Name] = i
	}
	return Plan{Score: s, Hash: hash, index: index}, nil
}

// Section returns the named section
func (p Plan) Section(name string) (Section, bool) {
	i, exists := p.index[name]
	if !exists {
		return Section{}, false
	}
	return p.Score.Sections[i], true
}

// Roots returns sections with no needs, in score order
func (p Plan) Roots() []Section {
	var roots []Section
	for _, sec := range p.Score.Sections {
		if len(sec.Needs) == 0 {
			roots = append(roots, sec)
		}
	}
	return roots
}

// SectionNames returns every section name in score order
func (p Plan) SectionNames() []string {
	names := make([]string, 0, len(p.Score.Sections))
	for _, sec := range p.Score.Sections {
		names = append(names, sec.Name)
	}
	return names
}
