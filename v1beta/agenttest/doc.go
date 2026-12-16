// Package agenttest provides a public testing kit for unit-testing v1beta agents,
// tool-calling loops, memory/RAG flows, streaming responses, and multi-agent
// workflows without making real LLM network calls or importing internal packages.
//
// Quick start:
//
//	weather := agenttest.NewTool("get_weather", "Look up weather").
//		WithResult("28C, sunny")
//
//	fake := agenttest.NewProvider().
//		ExpectUserContains("weather").
//		RespondWithToolCall("get_weather", map[string]interface{}{"city": "Pune"}).
//		ThenRespond("It's sunny in Pune.")
//
//	agent := agenttest.MustNewAgent(t, "weather-agent",
//		agenttest.WithProvider(fake),
//		agenttest.WithTools(weather),
//		agenttest.WithReasoning(true),
//	)
//
//	res, err := agent.Run(context.Background(), "What's the weather in Pune?")
//	// Assert res.Content, weather.AssertCalled(t, 1), fake.AssertExpectations(t)
package agenttest
