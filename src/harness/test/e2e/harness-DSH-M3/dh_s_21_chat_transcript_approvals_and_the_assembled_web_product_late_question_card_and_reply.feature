@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-late-question-card-and-reply @setup-compose
Feature: Late question card and reply (Stage 4.8)
  A question whose agent moved on, or whose host restarted, is still answerable:
  the card re-renders pending from the session's fold and posts to
  question.reply (POST /sessions/{sid}/questions/{call}), which resumes the
  session, reopens the question and queues exactly one answer message.

  Scenario: Late answer after restart becomes one message
    Given a session "s-late" over an embedded sqlite store whose log holds question/asked q1 for call "c1" and no answer
    And a host restarted on that store
    When POST /sessions/s-late/questions/c1 is sent with text "yes"
    Then the session "s-late" resumes
    And Restore reopened q1 as a pending card posting to "/sessions/s-late/questions/c1"
    And Reply journaled one question/answered for q1 with text "yes" by the "ui" channel
    And the inbox of "s-late" holds exactly one message "ans-q1" with Source question for call "c1"

  Scenario: Second and unknown answers
    Given a session "s-twice" over an embedded sqlite store whose log holds question/asked q1 for call "c1" and no answer
    And a host restarted on that store
    And q1 is already answered with text "yes"
    When question.reply is posted again for "c1" with text "no"
    Then it answers 409 "question/reply-queued"
    When question.reply is posted for "c9" with text "maybe"
    Then it answers 404 "question/unknown"
    When question.reply is posted for "c1" with text ""
    Then it answers 422 "question/invalid"
    And the inbox of "s-twice" holds exactly one message "ans-q1" with Source question for call "c1"

  Scenario: Card retargets at the deadline
    Given an open question card q1 for call "c1" of session "s1" asked with a 60s deadline
    And before the deadline its card posts to "/interactions/q1" and matches the committed golden "question-open"
    When the deadline passes and the card re-renders from the fold
    Then its state reads "pending"
    And its form posts to "/sessions/s1/questions/c1", not "/interactions/q1"
    And the card matches the committed golden "question-pending"
