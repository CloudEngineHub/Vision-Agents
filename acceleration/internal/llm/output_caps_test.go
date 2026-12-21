package llm

func (s *LLMSuite) TestAModelIsCappedAtItsOwnOutputCap() {
	caps := OutputCaps{"small": 10, "large": 30, "middle": 20}

	s.EqualValues(10, caps.For("small"))
	s.EqualValues(20, caps.For("middle"))
}

func (s *LLMSuite) TestAModelTheTableDoesNotNameGetsTheLargestOutputCap() {
	caps := OutputCaps{"small": 10, "large": 30, "middle": 20}

	s.EqualValues(30, caps.For("new"))
}
